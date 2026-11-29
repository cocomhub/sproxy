// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// writeInternalClean 在包内测试里落一条真实存在的 clean 条目（用于启动重建对账）。
func writeInternalClean(t *testing.T, p *Pool, ref EntryRef, data string) {
	t.Helper()
	h, err := p.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	t.Cleanup(h.Abort)
	if _, werr := h.Write([]byte(data)); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(data)), StateClean); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
}

// TestEvict_SkipsDuringRebuild 锁定淘汰与启动重建的并发语义：重建期间（rebuilding 置位）
// EvictTo 直接跳过本轮——不摘记录、不删物理文件；重建结束后恢复可淘汰。
func TestEvict_SkipsDuringRebuild(t *testing.T) {
	t.Parallel()
	p, _, _, root := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "data")
	path := filepath.Join(root, filepath.FromSlash(ref.LocalName()))

	started := make(chan struct{})
	release := make(chan struct{})
	p.rebuildHook = func() {
		close(started)
		<-release
	}
	done := make(chan error, 1)
	go func() { done <- p.Rebuild() }()
	<-started

	res, err := p.EvictTo(0)
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Groups != 0 || res.Entries != 0 || len(res.Paths) != 0 {
		t.Fatalf("重建期间不得淘汰，got %+v", res)
	}
	if _, ok := p.store.Get(ref); !ok {
		t.Fatal("重建期间记录必须保留")
	}

	close(release)
	if rerr := <-done; rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}

	if _, eerr := p.EvictTo(0); eerr != nil {
		t.Fatalf("EvictTo: %v", eerr)
	}
	if _, ok := p.store.Get(ref); ok {
		t.Fatal("重建结束后条目应可被淘汰")
	}
	if _, serr := os.Lstat(path); !errors.Is(serr, fs.ErrNotExist) {
		t.Fatalf("重建结束后物理文件应被删除: %v", serr)
	}
}

// TestEvictWorker_TickerRounds 锁定后台循环的周期巡检路径（Start 的立即一轮之外），
// 并确认 Stop 返回时 goroutine 已退出、状态已复位。
func TestEvictWorker_TickerRounds(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t)
	w := p.NewEvictWorker(time.Millisecond)
	fires := make(chan struct{}, 64)
	w.roundHook = func() {
		select {
		case fires <- struct{}{}:
		default:
		}
	}
	w.Start(context.Background())
	// 首轮立即执行 + 至少一轮 ticker 巡检。
	for i := range 2 {
		select {
		case <-fires:
		case <-time.After(testutil.ScaleTimeout(5 * time.Second)):
			t.Fatalf("worker 未在周期内巡检（第 %d 轮）", i+1)
		}
	}
	w.Stop()
	w.mu.Lock()
	running := w.running
	w.mu.Unlock()
	if running {
		t.Fatal("Stop 返回后 worker 必须已停止")
	}
}

// TestEvictWorker_CtxCancelStops 锁定「ctx 取消即退出」：取消传入的 ctx 后循环自行结束，
// 并把 running 复位（无需再调 Stop）；随后 Stop 仍幂等。
func TestEvictWorker_CtxCancelStops(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t)
	w := p.NewEvictWorker(time.Hour)
	fires := make(chan struct{}, 1)
	w.roundHook = func() {
		select {
		case fires <- struct{}{}:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)
	select {
	case <-fires:
	case <-time.After(testutil.ScaleTimeout(5 * time.Second)):
		t.Fatal("worker 未执行首轮巡检")
	}
	cancel()
	isRunning := func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.running
	}
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool { return !isRunning() }, "ctx 取消后 worker 必须退出")
	w.Stop()
}

// writeInternalState 经完整写入事务落一条指定状态的条目（包内辅助，供状态组合用例使用）。
func writeInternalState(t *testing.T, p *Pool, ref EntryRef, data string, state State) {
	t.Helper()
	h, err := p.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	t.Cleanup(h.Abort)
	if _, werr := h.Write([]byte(data)); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(data)), state); cerr != nil {
		t.Fatalf("Commit(%s): %v", state, cerr)
	}
}
