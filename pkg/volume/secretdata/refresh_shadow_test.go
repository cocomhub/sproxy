// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// refresh_shadow_test.go 钉住「重建期间读不中断 + 写快速失败 + 失败保留旧索引」（2026-12-05）。
//
// 原缺陷：`RefreshIndex` 持写锁跑完整扫描 ⇒ 5–40 分钟内该卷所有读写全部阻塞。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// gateListDirFS 让「卷根列举」阻塞到 release 关闭（模拟真实的长扫描），可选返回错误。
type gateListDirFS struct {
	syncpkg.FS
	gate    chan struct{}
	started chan struct{}
	fail    bool
	once    bool
}

func (g *gateListDirFS) ListDir(ctx context.Context, rel string) ([]syncpkg.Entry, error) {
	if rel == "" && !g.once {
		g.once = true
		if g.started != nil {
			close(g.started)
		}
		select {
		case <-g.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if g.fail {
			return nil, errors.New("boom: 外部卷列举失败")
		}
	}
	return g.FS.ListDir(ctx, rel)
}

// TestRefreshIndex_ReadsServedDuringScan 重建期间 Stat 立即返回（旧索引继续服务）。
func TestRefreshIndex_ReadsServedDuringScan(t *testing.T) {
	t.Parallel()
	fs := newFSSharedInner(t, syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/x.bin", strings.NewReader("hello"), 5, time.Now().UnixNano()); err != nil {
		t.Fatalf("写入: %v", err)
	}
	gate := &gateListDirFS{FS: fs.inner, gate: make(chan struct{}), started: make(chan struct{})}
	fs.inner = gate

	done := make(chan error, 1)
	go func() { done <- fs.RefreshIndex(context.Background()) }()
	<-gate.started // 扫描已开始（且不再持 live 写锁）

	// 关键断言：重建期间读仍可用（旧索引），且有超时兜底防止“测试自己挂住”。
	stCh := make(chan error, 1)
	go func() {
		_, err := fs.Stat(context.Background(), "a/x.bin")
		stCh <- err
	}()
	select {
	case err := <-stCh:
		if err != nil {
			t.Fatalf("重建期间 Stat 应成功（旧索引）: %v", err)
		}
	case <-time.After(testutil.ScaleTimeout(2 * time.Second)):
		t.Fatal("重建期间 Stat 被阻塞（旧索引未继续服务）")
	}

	// 写操作：快速失败（屏障），不是挂在锁上。
	if err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/y.bin", strings.NewReader("x"), 1, 0); !errors.Is(err, ErrRefreshInProgress) {
		t.Fatalf("重建期间写入应返回 ErrRefreshInProgress，实际 %v", err)
	}
	if got := fs.RefreshPhase(); got != "scanning" {
		t.Fatalf("阶段应为 scanning，实际 %q", got)
	}

	close(gate.gate)
	if err := <-done; err != nil {
		t.Fatalf("重建应成功: %v", err)
	}
	if err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/y.bin", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("重建完成后写入应恢复: %v", err)
	}
}

// TestRefreshIndex_FailureKeepsOldIndex 扫描失败 ⇒ 旧索引继续服务（不空视图、不脏数据）。
func TestRefreshIndex_FailureKeepsOldIndex(t *testing.T) {
	t.Parallel()
	fs := newFSSharedInner(t, syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/x.bin", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	gate := &gateListDirFS{FS: fs.inner, gate: make(chan struct{}), fail: true}
	close(gate.gate)
	fs.inner = gate

	if err := fs.RefreshIndex(context.Background()); err == nil {
		t.Fatal("扫描失败必须返回错误")
	}
	if _, err := fs.Stat(context.Background(), "a/x.bin"); err != nil {
		t.Fatalf("失败后旧索引必须继续服务: %v", err)
	}
	if fs.Refreshing() {
		t.Fatal("失败后必须清除 refreshing 标记（否则写永远被拒）")
	}
}

// TestRefreshIndex_ConcurrentCallsRejected 重建进行中再次刷新 ⇒ ErrRefreshInProgress（单飞）。
func TestRefreshIndex_ConcurrentCallsRejected(t *testing.T) {
	t.Parallel()
	fs := newFSSharedInner(t, syncpkg.NewLocalFS(t.TempDir(), nil))
	gate := &gateListDirFS{FS: fs.inner, gate: make(chan struct{}), started: make(chan struct{})}
	fs.inner = gate
	done := make(chan error, 1)
	go func() { done <- fs.RefreshIndex(context.Background()) }()
	<-gate.started
	if err := fs.RefreshIndex(context.Background()); !errors.Is(err, ErrRefreshInProgress) {
		t.Fatalf("并发刷新应被拒，实际 %v", err)
	}
	close(gate.gate)
	if err := <-done; err != nil {
		t.Fatalf("首次刷新应成功: %v", err)
	}
}
