// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestBackupQuotaFS_PassthroughAndLedger 钉住备份写面装饰器：只读/目录方法透传 inner，
// 写入在 scope/pool/持久账本三处记账，删除与覆盖改名释放旧字节（幂等：缺失不报错）。
func TestBackupQuotaFS_PassthroughAndLedger(t *testing.T) {
	t.Parallel()
	q, pool, sm, inner := QuotaFSFixture(t)
	ctx := context.Background()

	if err := q.MakeDir(ctx, "dir"); err != nil {
		t.Fatalf("MakeDir 应透传: %v", err)
	}
	if err := q.WriteFile(ctx, syncpkg.LogicalKey{}, "dir/a.bin", bytes.NewReader(bytes.Repeat([]byte("x"), 40)), 40, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if got := pool.Usage(); got != 40 {
		t.Fatalf("卷池 Usage=%d want 40（写成功应 Commit）", got)
	}
	if got := sm.Usage(); got != 40 {
		t.Fatalf("持久账本 Usage=%d want 40", got)
	}
	if e, err := q.Stat(ctx, "dir/a.bin"); err != nil || e == nil || e.Size != 40 {
		t.Fatalf("Stat 应透传 inner: e=%v err=%v", e, err)
	}
	if list, err := q.ListDir(ctx, "dir"); err != nil || len(list) != 1 {
		t.Fatalf("ListDir 应透传 inner: %v %v", list, err)
	}
	rc, err := q.OpenRead(ctx, "dir/a.bin")
	if err != nil {
		t.Fatalf("OpenRead 应透传 inner: %v", err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || len(data) != 40 {
		t.Fatalf("OpenRead 内容异常: %d %v", len(data), err)
	}
	if q.Inner() != syncpkg.FS(inner) {
		t.Fatal("Inner 应返回被包装 FS（staging 能力判定依赖）")
	}
	// WithStagingQuota 转发到内层：inner 未实现 StagingQuotaCapable ⇒ 空操作（不 panic）。
	q.WithStagingQuota(nil)

	// 覆盖改名：目标旧字节释放（源字节已在写入时计入，改名不重计）。
	if err := q.WriteFile(ctx, syncpkg.LogicalKey{}, "dir/b.bin", bytes.NewReader(bytes.Repeat([]byte("y"), 10)), 10, 0); err != nil {
		t.Fatalf("WriteFile b: %v", err)
	}
	if got := pool.Usage(); got != 50 {
		t.Fatalf("写两文件后 Usage=%d want 50", got)
	}
	if err := q.Rename(ctx, "dir/a.bin", "dir/b.bin"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got := pool.Usage(); got != 40 {
		t.Fatalf("覆盖改名后 Usage=%d want 40（旧目标 10 字节应释放）", got)
	}
	if err := q.Delete(ctx, "dir/b.bin"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := pool.Usage(); got != 0 {
		t.Fatalf("删除后 Usage=%d want 0", got)
	}
	// 删除不存在的键：inner 返回 not-exist ⇒ 错误透传且不记账。
	if err := q.Delete(ctx, "dir/missing.bin"); err == nil {
		t.Fatal("删除不存在的键应返回 inner 错误")
	}
}

// TestBackupReservation_ReleaseAndSettle 钉住三预留聚合的释放/对账语义：
// Release 归还三本账；settleSM 走「Release(pre)+TryReserve(actual)」；写失败回退预留。
func TestBackupReservation_ReleaseAndSettle(t *testing.T) {
	t.Parallel()
	pool := quota.NewPool(1000)
	sm := capacity.NewStorageManager(t.TempDir(), 1000, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(sm.Stop)
	sc := pool.Scope("/tenant/alice", 1000)

	ctx := context.Background()

	// ① Commit：预留转已确认占用，持久账本按实际大小对账（30 → 20 ⇒ 释放 10）。
	res, err := sc.WaitReserve(ctx, 30, quota.DefaultWaitTimeout)
	if err != nil {
		t.Fatalf("WaitReserve: %v", err)
	}
	if serr := sm.TryReserve(30, capacity.CategoryChunked); serr != nil {
		t.Fatalf("sm.TryReserve: %v", serr)
	}
	r := &Reservation{scope: res, sm: sm, cat: capacity.CategoryChunked, log: slog.New(slog.NewTextHandler(io.Discard, nil)), smPre: 30}
	r.Commit(20)
	if got := sm.Usage(); got != 20 {
		t.Fatalf("Commit 后持久账本 Usage=%d want 20", got)
	}
	if got := sc.Usage(); got != 20 {
		t.Fatalf("Commit 后 Scope Usage=%d want 20", got)
	}

	// ② Release（写失败/取消）：归还 scope + 持久账本预留。
	res2, err := sc.WaitReserve(ctx, 30, quota.DefaultWaitTimeout)
	if err != nil {
		t.Fatalf("WaitReserve: %v", err)
	}
	if err := sm.TryReserve(30, capacity.CategoryChunked); err != nil {
		t.Fatalf("sm.TryReserve: %v", err)
	}
	fail := &Reservation{scope: res2, sm: sm, cat: capacity.CategoryChunked, log: slog.New(slog.NewTextHandler(io.Discard, nil)), smPre: 30}
	fail.Release()
	if got := sc.Usage(); got != 20 {
		t.Fatalf("Release 后 Scope Usage=%d want 20（仅归还本次预留）", got)
	}
	if got := sm.Usage(); got != 20 {
		t.Fatalf("Release 后持久账本 Usage=%d want 20", got)
	}
	fail.Release() // 一次性（已 done）⇒ 不重复扣减
	if got := sm.Usage(); got != 20 {
		t.Fatalf("重复 Release 不应重复扣减, Usage=%d", got)
	}

	// ③ releaseSM 回退持久账本预留。
	if err := sm.TryReserve(15, capacity.CategoryChunked); err != nil {
		t.Fatalf("sm.TryReserve: %v", err)
	}
	back := &Reservation{sm: sm, cat: capacity.CategoryChunked, smPre: 15}
	back.releaseSM()
	if got := sm.Usage(); got != 20 {
		t.Fatalf("releaseSM 后 Usage=%d want 20", got)
	}
	back.releaseSM() // 已清零 ⇒ 无操作
}

// TestBackupReservation_ReserveMemoryRollback 钉住「卷池预留失败 ⇒ 回退已成功的 Scope」：
// 否则一次失败请求会永久占用 owner 配额（泄漏）。
func TestBackupReservation_ReserveMemoryRollback(t *testing.T) {
	t.Parallel()
	scopePool := quota.NewPool(1000)
	sc := scopePool.Scope("/tenant/alice", 1000)
	tinyPool := quota.NewPool(10) // 不足 20 ⇒ 卷池预留失败
	r := &Reservation{}
	err := r.reserveMemory(context.Background(), 20, sc, tinyPool, 50_000_000)
	if err == nil {
		t.Fatal("卷池不足时 reserveMemory 应返回错误")
	}
	if got := sc.Usage(); got != 0 {
		t.Fatalf("回退后 Scope Usage=%d want 0（预留泄漏）", got)
	}
	if r.scope != nil {
		t.Fatal("回退后 reservation.scope 应为 nil")
	}
}

// QuotaFSFixture 构造带三本账的备份写面（inner = 内存 FS）。
func QuotaFSFixture(t *testing.T) (*QuotaFS, *quota.Pool, *capacity.StorageManager, syncpkg.FS) {
	t.Helper()
	// Scope 与卷池**必须是两棵独立的池**（Scope 会向父链聚合；挂在卷池下会双计）。
	tenantPool := quota.NewPool(1000)
	pool := quota.NewPool(1000)
	sm := capacity.NewStorageManager(t.TempDir(), 1000, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(sm.Stop)
	inner := syncpkg.NewLocalFS(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	q := &QuotaFS{
		inner:       inner,
		scope:       tenantPool.Scope("/tenant/alice", 1000),
		pool:        pool,
		sm:          sm,
		cat:         capacity.CategoryChunked,
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		waitTimeout: 50_000_000, // 50ms：容量不足时不白等 30s
	}
	return q, pool, sm, inner
}
