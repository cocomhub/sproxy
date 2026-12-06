// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// blockDeleteFS 让第 2 次及以后的 Delete 阻塞（第 1 次是 meta ⇒ 放行），用于观察
// 「分块删除期间是否还握着卷锁」。
type blockDeleteFS struct {
	syncpkg.FS
	blocked chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	calls   int
}

func (b *blockDeleteFS) Delete(ctx context.Context, p string) error {
	b.mu.Lock()
	b.calls++
	n := b.calls
	b.mu.Unlock()
	if n == 1 {
		return b.FS.Delete(ctx, p) // meta：锁内删除
	}
	b.once.Do(func() { close(b.blocked) })
	select {
	case <-b.release:
		return b.FS.Delete(ctx, p)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestDelete_ChunkDeletionDoesNotHoldVolumeLock 锁定：meta 删除后在**锁外**并行删分块，
// 因此 Delete 进行期间其它卷操作（ListDir 需 RLock）不被阻塞。
func TestDelete_ChunkDeletionDoesNotHoldVolumeLock(t *testing.T) {
	t.Parallel()
	inner := syncpkg.NewLocalFS(t.TempDir(), nil)
	fs := newFSSharedInner(t, inner)
	ctx := context.Background()
	data := bytes.Repeat([]byte("x"), 4096)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.bin", bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	blocking := &blockDeleteFS{FS: inner, blocked: make(chan struct{}), release: make(chan struct{})}
	fs.inner = blocking
	delDone := make(chan error, 1)
	go func() { delDone <- fs.Delete(ctx, "a.bin") }()

	select {
	case <-blocking.blocked:
	case <-time.After(testutil.ScaleTimeout(3 * time.Second)):
		t.Fatal("未进入分块删除阶段")
	}

	listDone := make(chan struct{})
	go func() {
		_, _ = fs.ListDir(ctx, "")
		close(listDone)
	}()
	select {
	case <-listDone:
	case <-time.After(testutil.ScaleTimeout(2 * time.Second)):
		t.Fatal("分块删除期间仍持有卷锁（ListDir 被阻塞）")
	}
	close(blocking.release)
	if err := <-delDone; err != nil {
		t.Fatalf("Delete: %v", err)
	}
}
