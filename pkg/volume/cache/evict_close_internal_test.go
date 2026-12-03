// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// evict_close_internal_test.go 钉住 P1-7 的「可中断」部分：进程关闭 / worker 停止时取消
// ctx，淘汰必须在**下一批之前**收手，而不是把整轮（可能几十万条）跑完；单条补传上传同样
// 带 deadline，避免对端不响应时 Close 被无限期拖住。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// newCancelPool 构造单盘池（MaxBytes 很小，使「已用 > 淘汰目标」恒成立）。
func newCancelPool(t *testing.T, maxBytes int64) (*Pool, *Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, perr := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: maxBytes}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if perr != nil {
		t.Fatalf("Open: %v", perr)
	}
	p.StopFlusher()
	t.Cleanup(func() { _ = p.Close() })
	return p, store
}

// TestEvict_StopsOnCanceledContext 锁定取消语义：已取消的 ctx 不得再摘除任何条目。
func TestEvict_StopsOnCanceledContext(t *testing.T) {
	t.Parallel()
	p, _ := newCancelPool(t, 1)
	for i := range 5 {
		e := Entry{Owner: "o", Volume: "v",
			Path: "o/user/f-" + string(rune('a'+i)), Size: 1, State: StateClean, Storage: 0}
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%d): %v", i, err)
		}
	}
	before := len(p.Entries())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := p.evictToCtx(ctx, -1, 0)
	if err != nil {
		t.Fatalf("evictToCtx: %v", err)
	}
	if res.Entries != 0 {
		t.Fatalf("已取消的 ctx 不得摘除条目：evicted=%d", res.Entries)
	}
	if got := len(p.Entries()); got != before {
		t.Fatalf("条目数 = %d，期望保持 %d", got, before)
	}
	// 对照：不取消时正常淘汰（语义未被永久削弱）。
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if got := len(p.Entries()); got != 0 {
		t.Fatalf("未取消时应正常清空：entries=%d", got)
	}
}

// TestEvictWorker_RoundStopsOnCanceledContext 后台 worker 的一轮同样受 ctx 约束。
func TestEvictWorker_RoundStopsOnCanceledContext(t *testing.T) {
	t.Parallel()
	p, _ := newCancelPool(t, 1)
	for i := range 3 {
		e := Entry{Owner: "o", Volume: "v",
			Path: "o/user/w-" + string(rune('a'+i)), Size: 1, State: StateClean, Storage: 0}
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%d): %v", i, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.NewEvictWorker(time.Hour).RunOnce(ctx)
	if got := len(p.Entries()); got != 3 {
		t.Fatalf("取消后的 round 不得淘汰：entries=%d", got)
	}
}

// TestRecoverManager_UploadHonorsDeadline 单条补传上传必须带 deadline：对端不响应时
// 本轮返回 DeadlineExceeded、条目保留 awaiting_upload（可下次重试），不阻塞调用方。
func TestRecoverManager_UploadHonorsDeadline(t *testing.T) {
	t.Parallel()
	p, _, _ := newPerfPool(t, 0)
	const pathWant = "o/user/a"
	content := []byte("payload")
	sum := sha256.Sum256(content)
	ref := EntryRef{Owner: "o", Volume: "v", Path: pathWant}
	h, err := p.BeginWrite(ref, int64(len(content)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write(content); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(content)), StateAwaitingUpload,
		CommitMeta{LocalHash: hex.EncodeToString(sum[:])}); cerr != nil {
		t.Fatalf("Commit(awaiting_upload): %v", cerr)
	}

	var uploadCtxErr error
	mgr := NewRecoverManager(p, func(ctx context.Context, _ EntryRef, _ string) error {
		<-ctx.Done()
		uploadCtxErr = ctx.Err()
		return ctx.Err()
	})
	mgr.uploadTimeout = 20 * time.Millisecond
	n, rerr := mgr.Recover(context.Background())
	if n != 0 {
		t.Fatalf("超时不应急收口：n=%d", n)
	}
	if !errors.Is(rerr, context.DeadlineExceeded) {
		t.Fatalf("本轮应报告 DeadlineExceeded：%v", rerr)
	}
	if !errors.Is(uploadCtxErr, context.DeadlineExceeded) {
		t.Fatalf("上传 ctx 必须带 deadline：%v", uploadCtxErr)
	}
	if e, ok := p.Entry(ref); !ok || e.State != StateAwaitingUpload {
		t.Fatalf("超时后条目必须保留 awaiting_upload：ok=%v state=%q", ok, e.State)
	}
}
