// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/backupview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	storageKey "github.com/cocomhub/sproxy/pkg/sync"
)

// sizeCaptureFS 记录 inner 收到的 WriteFile 声明 size（用于断言传入的是逻辑长度）。
type sizeCaptureFS struct {
	*quotaMemFS
	lastSize int64
}

func (m *sizeCaptureFS) WriteFile(ctx context.Context, key storage.LogicalKey, rel string, r io.Reader, size, mtime int64) error {
	m.lastSize = size
	return m.quotaMemFS.WriteFile(ctx, key, rel, r, size, mtime)
}

// TestBackupQuotaFS_InnerReceivesLogicalSize 记账按物理口径折算，但传给 inner 的 size
// 必须是源条目的逻辑长度（inner 如 TrustedVolumeFS 用它初始化 meta 计算器；传物理长度
// 会让加密卷目标按错误尺寸算 meta/触发不必要的自愈）。
func TestBackupQuotaFS_InnerReceivesLogicalSize(t *testing.T) {
	t.Parallel()
	phys := func(n int64) int64 { return n * 2 }
	pool := quota.NewPool(1 << 20)
	scope := pool.Scope("/tenant/alice/user", 1<<20)
	inner := &sizeCaptureFS{quotaMemFS: &quotaMemFS{files: map[string]string{}}}
	q := backupview.NewQuotaFS(inner, scope, nil, nil, capacity.CategoryChunked, nil, 0, phys)
	const n = 100
	if err := q.WriteFile(context.Background(), storage.LogicalKey{}, "a.bin", strings.NewReader(strings.Repeat("x", n)), n, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if inner.lastSize != n {
		t.Fatalf("inner 收到 size=%d want %d（逻辑长度，不得传物理折算值）", inner.lastSize, n)
	}
	if got := scope.Usage(); got != phys(n) {
		t.Fatalf("账本仍必须按物理口径: usage=%d want %d", got, phys(n))
	}
}

// TestBackupQuotaFS_OverwriteAtLimitUsesNetDelta 覆盖写只预留净增量：目标配额恰好用满时，
// 覆盖同大小/更小文件不应被 507 误拒；增长超过余量仍必须拒绝且保留旧内容。
func TestBackupQuotaFS_OverwriteAtLimitUsesNetDelta(t *testing.T) {
	t.Parallel()
	phys := func(n int64) int64 { return n * 2 }
	const n = 100
	limit := phys(n)
	pool := quota.NewPool(limit)
	scope := pool.Scope("/tenant/alice/user", limit)
	volPool := quota.NewPool(limit)
	inner := &sizeCaptureFS{quotaMemFS: &quotaMemFS{files: map[string]string{}}}
	sm := capacity.NewStorageManager(t.TempDir(), limit, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(sm.Stop)
	q := backupview.NewQuotaFS(inner, scope, volPool, sm, capacity.CategoryChunked, nil, 20*time.Millisecond, phys)
	ctx := context.Background()

	if err := q.WriteFile(ctx, storage.LogicalKey{}, "a.bin", strings.NewReader(strings.Repeat("x", n)), n, 0); err != nil {
		t.Fatalf("首写: %v", err)
	}
	if got := scope.Usage(); got != limit {
		t.Fatalf("首写后用量=%d want %d", got, limit)
	}
	if got := sm.Usage(); got != limit {
		t.Fatalf("首写后持久账本用量=%d want %d", got, limit)
	}
	if got := volPool.Usage(); got != limit {
		t.Fatalf("首写后卷池用量=%d want %d", got, limit)
	}
	// 同大小覆盖：净增 0，不得因「旧对象仍占账」而重新预留整个文件。
	same := strings.Repeat("y", n)
	if err := q.WriteFile(ctx, storage.LogicalKey{}, "a.bin", strings.NewReader(same), n, 0); err != nil {
		t.Fatalf("配额满时同大小覆盖写应成功: %v", err)
	}
	if inner.files["a.bin"] != same {
		t.Fatal("覆盖后内容未更新")
	}
	if got := scope.Usage(); got != limit {
		t.Fatalf("同大小覆盖后用量=%d want %d", got, limit)
	}
	if got := sm.Usage(); got != limit {
		t.Fatalf("同大小覆盖后持久账本用量=%d want %d", got, limit)
	}
	if got := volPool.Usage(); got != limit {
		t.Fatalf("同大小覆盖后卷池用量=%d want %d", got, limit)
	}
	// 缩小覆盖：净减，必须成功并释放差额。
	small := strings.Repeat("z", n/2)
	if err := q.WriteFile(ctx, storage.LogicalKey{}, "a.bin", strings.NewReader(small), n/2, 0); err != nil {
		t.Fatalf("缩小覆盖写应成功: %v", err)
	}
	if got, want := scope.Usage(), phys(n/2); got != want {
		t.Fatalf("缩小后用量=%d want %d", got, want)
	}
	if got, want := sm.Usage(), phys(n/2); got != want {
		t.Fatalf("缩小后持久账本用量=%d want %d", got, want)
	}
	if got, want := volPool.Usage(), phys(n/2); got != want {
		t.Fatalf("缩小后卷池用量=%d want %d", got, want)
	}
	// 增长超过剩余容量：必须拒绝且不破坏既有文件。
	if err := q.WriteFile(ctx, storage.LogicalKey{}, "a.bin", strings.NewReader(strings.Repeat("w", 2*n)), 2*n, 0); err == nil {
		t.Fatal("超出余量的覆盖写必须被拒绝")
	}
	if inner.files["a.bin"] != small {
		t.Fatal("被拒覆盖写不得改动既有内容")
	}
	if got, want := scope.Usage(), phys(n/2); got != want {
		t.Fatalf("失败后用量=%d want %d", got, want)
	}
	if got, want := sm.Usage(), phys(n/2); got != want {
		t.Fatalf("失败后持久账本用量=%d want %d", got, want)
	}
	if got, want := volPool.Usage(), phys(n/2); got != want {
		t.Fatalf("失败后卷池用量=%d want %d", got, want)
	}
}

var _ storageKey.FS = (*sizeCaptureFS)(nil)
