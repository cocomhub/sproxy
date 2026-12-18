// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// chunked_complete_charge_authority_test.go —— 钉住**分块上传 complete 的配额结算口径**。
//
// 背景（真实缺陷）：`settleCompleteQuota` 提交/结算新文件字节用
// `physicalCharge(root, session.TotalSize)`（**公式**折算），而释放侧旧值 `prev` 走
// `releaseChargeFor`（**卷自报实测足迹**优先）。对 **secretdata** 这类封装卷，公式折算只按长度
// 线性放大，覆盖不到 meta blob pad（pad 到 [base, 2·base)）与 XOR parity ⇒ 账本**低于**真实
// 占用（owner 配额与卷容量池都虚低 ⇒ 可超限写入，不安全方向）；外部卷分支更彻底——调用点传
// `tnt=nil` ⇒ `root=nil` ⇒ `physicalCharge` 退化为恒等，结算与物理口径**完全脱钩**。
//
// 口径必须与写路径同源（`settleSize`，写内核唯一入口）：**卷自报实测足迹优先**，公式只作
// 能力缺失时的回落。
//
// 变异：① 把结算侧改回 `physicalCharge(root, session.TotalSize)`（去掉足迹优先）⇒ 前两条红；
// ② 把覆盖写旧值查询的键去掉 `strings.TrimPrefix(rel, "user/")`（传带前缀的 `rel`）⇒ 第四条红。

// recordingPhysFootprint 是**记录入参**的足迹替身：恒报 foot，同时把 (卷, owner, 路径) 记下，
// 让用例能一并断言「查询键是**用户可见路径**（不含 `user/` 前缀，与 `settleSize`/
// `releaseChargeFor` 口径一致）」——只断言金额会漏掉键推导错误（用错前缀 ⇒ 查不到 ⇒ 静默回落
// 公式，与本次缺陷同形）。
type recordingPhysFootprint struct {
	foot  int64
	calls int
	vol   string
	owner string
	path  string
}

func (f *recordingPhysFootprint) PhysFootprint(volName, owner, remotePath string) (int64, bool) {
	f.calls++
	f.vol, f.owner, f.path = volName, owner, remotePath
	return f.foot, true
}

func (f *recordingPhysFootprint) PhysBound(_, _ string, logical int64) int64 { return logical }

func (f *recordingPhysFootprint) DirChainFootprint(_, _, _ string) (int64, bool) { return 0, false }

func (f *recordingPhysFootprint) DirPhysBound(_, _ string) int64 { return 0 }

// chunkedCompleteChargeEnv 构造「卷自报足迹」卷型的分块 complete 结算环境：真实 owner 配额
// Scope + 真实卷容量池各预留 bound；足迹能力恒报 foot。TotalSize 与 foot 刻意不同——否则区分不出
// 「公式折算」与「实测足迹」两条口径。
func chunkedCompleteChargeEnv(t *testing.T, foot, bound int64) (*dirsEnv, *quota.Scope, *quota.Pool, *ChunkedUploadSession) {
	t.Helper()
	e := newDirsEnv(t)
	e.phys = &recordingPhysFootprint{foot: foot}
	e.rebuild()

	scope := e.quotaScopeFor("alice", "user/big.bin")
	if scope == nil {
		t.Fatal("owner Scope 不可用（测试前提不成立）")
	}
	res, err := scope.TryReserve(bound)
	if err != nil {
		t.Fatalf("owner Scope 预留: %v", err)
	}
	pool := quota.NewPool(0)
	poolRes, err := pool.TryReserve(bound)
	if err != nil {
		t.Fatalf("卷容量池预留: %v", err)
	}
	session := &ChunkedUploadSession{
		UploadID:    "u1",
		Filename:    "big.bin",
		TotalSize:   1000, // 逻辑长度：与 foot 不同（口径可区分）
		Reservation: res,
		Pool:        pool,
		PoolRes:     poolRes,
		Volume:      "vault",
	}
	return e, scope, pool, session
}

// TestSettleCompleteQuota_LocalTarget_UsesVolumeFootprint 覆盖本地卷目标（tnt 非 nil，与
// `UploadComplete` 的本地 rename 路径同形）：结算必须等于**卷自报足迹**，而非公式折算值。
func TestSettleCompleteQuota_LocalTarget_UsesVolumeFootprint(t *testing.T) {
	t.Parallel()
	const foot = int64(3 << 20)
	e, scope, pool, session := chunkedCompleteChargeEnv(t, foot, foot)

	e.svc.settleCompleteQuota(session, "alice", "user/big.bin", 0, e.tenantFor("alice"))

	if got := scope.Usage(); got != foot {
		t.Fatalf("owner 配额=%d want %d（分块 complete 必须按卷自报足迹结算，而非公式折算 %d）",
			got, foot, session.TotalSize)
	}
	if got := pool.Usage(); got != foot {
		t.Fatalf("卷容量池=%d want %d（双账本必须同口径）", got, foot)
	}
	if scope.Reserved() != 0 || pool.Reserved() != 0 {
		t.Fatalf("预留应结算为 0: scope=%d pool=%d", scope.Reserved(), pool.Reserved())
	}
	if session.Reservation != nil || session.Pool != nil || session.PoolRes != nil {
		t.Fatal("结算后应清空会话预留句柄（防重复结算）")
	}
	phys, ok := e.phys.(*recordingPhysFootprint)
	if !ok {
		t.Fatal("替身类型断言失败（测试基建问题）")
	}
	if phys.calls == 0 {
		t.Fatal("结算未查询卷自报足迹（口径未与 settleSize 同源）")
	}
	if phys.vol != "vault" {
		t.Fatalf("足迹查询卷名=%q want %q（应为会话目标卷）", phys.vol, "vault")
	}
	if phys.path != "big.bin" {
		t.Fatalf("足迹查询路径=%q want %q（用户可见路径，不含 user/ 前缀——与 settleSize 同口径）",
			phys.path, "big.bin")
	}
}

// TestSettleCompleteQuota_ExternalTarget_UsesVolumeFootprint 覆盖外部卷目标：
// `completeExternalTransfer` 的调用点传 `tnt=nil`（外部卷无本地根）——结算**不得**因此退化为
// 恒等（`root=nil ⇒ physicalCharge` 恒等），仍须按目标卷自报足迹结算。
func TestSettleCompleteQuota_ExternalTarget_UsesVolumeFootprint(t *testing.T) {
	t.Parallel()
	const foot = int64(2 << 20)
	e, scope, pool, session := chunkedCompleteChargeEnv(t, foot, foot)

	e.svc.settleCompleteQuota(session, "alice", "user/big.bin", 0, nil)

	if got := scope.Usage(); got != foot {
		t.Fatalf("owner 配额=%d want %d（外部卷目标结算不得因 tnt=nil 退化为恒等）", got, foot)
	}
	if got := pool.Usage(); got != foot {
		t.Fatalf("卷容量池=%d want %d（外部卷目标双账本同口径）", got, foot)
	}
}

// TestSettleCompleteQuota_NoFootprintCapability_FallsBack 覆盖**无足迹能力**（明文/加密本地卷
// 不实现该能力）：回落公式折算（此时 root 非加密 ⇒ 恒等 = 逻辑长度）——保证修复不改变非足迹卷的
// 既有行为（零回归）。
func TestSettleCompleteQuota_NoFootprintCapability_FallsBack(t *testing.T) {
	t.Parallel()
	e := newDirsEnv(t) // 未装配足迹能力
	scope := e.quotaScopeFor("alice", "user/big.bin")
	if scope == nil {
		t.Fatal("owner Scope 不可用（测试前提不成立）")
	}
	res, err := scope.TryReserve(1000)
	if err != nil {
		t.Fatalf("owner Scope 预留: %v", err)
	}
	session := &ChunkedUploadSession{
		UploadID: "u1", Filename: "big.bin", TotalSize: 1000,
		Reservation: res, Volume: "vault",
	}

	e.svc.settleCompleteQuota(session, "alice", "user/big.bin", 0, e.tenantFor("alice"))

	if got := scope.Usage(); got != 1000 {
		t.Fatalf("无足迹能力时应回落公式折算（明文卷 = 逻辑长度）: got=%d want 1000", got)
	}
}

// TestBackupCompleteVersion_PrevQueriesFootprintWithUserVisiblePath 覆盖写（complete 路径）的旧值
// `prev` 必须按**卷自报实测足迹**取（与结算同源），且查询键须是**用户可见路径**（不含 `user/`
// 前缀）——传 `user/big.bin` 会被卷层解析为 `<owner>/user/user/big.bin` ⇒ 查不到 ⇒ 静默回落
// `Stat` 尺寸 ⇒ 对 secretdata 每次覆盖写泄漏 (足迹 − 逻辑) 幽灵占用（「释放≠结算」同族缺陷）。
//
// 变异：把 `strings.TrimPrefix(rel, "user/")` 去掉（传带前缀的 `rel`）⇒ 本用例红。
func TestBackupCompleteVersion_PrevQueriesFootprintWithUserVisiblePath(t *testing.T) {
	t.Parallel()
	const foot = int64(5 << 20)
	e := newDirsEnv(t)
	e.phys = &recordingPhysFootprint{foot: foot}
	e.rebuild()

	tnt := e.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("租户不可用（测试前提不成立）")
	}
	// 预置已存在的目标文件（覆盖写场景）：backupCompleteVersion 仅在 Stat 成功时才取 prev。
	dir := filepath.Join(e.root, "alice", "user")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("预置目标目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), []byte("old"), 0o644); err != nil {
		t.Fatalf("预置目标文件: %v", err)
	}

	_, prev := e.svc.backupCompleteVersion(context.Background(), tnt, "user/big.bin", "alice", "big.bin")

	if prev != foot {
		t.Fatalf("覆盖写旧值 prev=%d want %d（必须按卷自报足迹，而非 Stat 尺寸）", prev, foot)
	}
	phys, ok := e.phys.(*recordingPhysFootprint)
	if !ok {
		t.Fatal("替身类型断言失败（测试基建问题）")
	}
	if phys.calls == 0 {
		t.Fatal("覆盖写未查询卷自报足迹（释放侧未与结算同源）")
	}
	if phys.path != "big.bin" {
		t.Fatalf("足迹查询路径=%q want %q（用户可见路径，不含 user/ 前缀——与 settleSize 同口径）",
			phys.path, "big.bin")
	}
}
