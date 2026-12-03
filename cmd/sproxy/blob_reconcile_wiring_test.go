// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/ext/baidupcs"
)

// fakeReconcileCap 是 ReconcileCapable 的测试替身（记录调用、可控 pending 集合）。
type fakeReconcileCap struct {
	pending  []baidupcs.PendingReconcile
	retryErr error
	gotRel   string
	gotCopy  string
	removed  []string
	// 存量扫描 / 无副本修复（2026-12-02 新增能力）
	scanKeys     []string
	scanErr      error
	repaired     []string
	repairOneErr error
}

func (f *fakeReconcileCap) RetryBlobMD5Reconcile(_ context.Context, key, localCopy string) error {
	f.gotRel, f.gotCopy = key, localCopy
	return f.retryErr
}
func (f *fakeReconcileCap) PendingReconcile() []baidupcs.PendingReconcile { return f.pending }
func (f *fakeReconcileCap) RemovePendingReconcile(localCopy string) error {
	f.removed = append(f.removed, localCopy)
	return nil
}

// ScanUnreliableMD5 实现 2026-12-02 新增的存量扫描能力（本替身默认返回空）。
func (f *fakeReconcileCap) ScanUnreliableMD5(context.Context, string) ([]string, error) {
	return f.scanKeys, f.scanErr
}

// RepairOne 实现「无副本也能修」的路径（2026-12-02）。
func (f *fakeReconcileCap) RepairOne(_ context.Context, key string) error {
	f.repaired = append(f.repaired, key)
	return f.repairOneErr
}

// TestBlobReconcileWiring_LooksUpCopyByRelAndRoutes 锁定接线器的核心契约：
//   - 按**卷名**路由到对应能力（卷未登记 ⇒ 报错转人工，绝不静默成功）；
//   - 副本**按 (volume, rel) 反查**（不是由事项携带）⇒ 事项 Path 可用稳定的 rel；
//   - 反查不到副本 ⇒ 报错（无源可传 ⇒ 转人工）。
func TestBlobReconcileWiring_LooksUpCopyByRelAndRoutes(t *testing.T) {
	t.Parallel()
	capA := &fakeReconcileCap{pending: []baidupcs.PendingReconcile{{Key: "jav/a.bin", LocalCopy: "/tmp/p1/blob"}}}
	w := newBlobReconcileWiring(nil)
	w.register("volA", capA)

	if err := w.retry(context.Background(), "volA", "jav/a.bin"); err != nil {
		t.Fatalf("应路由成功，得到 %v", err)
	}
	if capA.gotRel != "jav/a.bin" || capA.gotCopy != "/tmp/p1/blob" {
		t.Fatalf("反查/透传错位：rel=%q copy=%q", capA.gotRel, capA.gotCopy)
	}

	// 卷未登记 ⇒ 错误（转人工）
	if err := w.retry(context.Background(), "volX", "jav/a.bin"); err == nil {
		t.Fatal("未登记卷必须报错")
	}
	// rel 无对应副本 ⇒ **回落 RepairOne**（存量对象无副本，自带读回修复；2026-12-02）
	if err := w.retry(context.Background(), "volA", "jav/missing.bin"); err != nil {
		t.Fatalf("无副本应回落 RepairOne（存量修复路径），得到 %v", err)
	}
	if len(capA.repaired) != 1 || capA.repaired[0] != "jav/missing.bin" {
		t.Fatalf("应调用 RepairOne(jav/missing.bin)，实际 %v", capA.repaired)
	}
	// 能力返回错误 ⇒ 原样上抛（供 issues 退避）
	capA.retryErr = errors.New("仍未收敛")
	if err := w.retry(context.Background(), "volA", "jav/a.bin"); !errors.Is(err, capA.retryErr) {
		t.Fatalf("动作错误应透传，得到 %v", err)
	}
}

// TestBlobReconcileWiring_StartupScanReRegisters 锁定⑥：启动扫描把各卷 pending 项重新登记为事项，
// 并把**无法定位（rel/副本为空）**的条目标记为 skipped（不猜、不静默删）。
func TestBlobReconcileWiring_StartupScanReRegisters(t *testing.T) {
	t.Parallel()
	var reported [][2]string
	w := newBlobReconcileWiring(func(volume, rel, localCopy string) {
		reported = append(reported, [2]string{volume, rel})
	})
	w.register("volA", &fakeReconcileCap{pending: []baidupcs.PendingReconcile{
		{Key: "jav/a.bin", LocalCopy: "/tmp/p1/a"},
		{Key: "", LocalCopy: "/tmp/p1/broken"}, // 元数据损坏 ⇒ 跳过
	}})
	w.register("volB", &fakeReconcileCap{pending: []baidupcs.PendingReconcile{
		{Key: "jav/c.bin", LocalCopy: "/tmp/p2/c"},
	}})

	reportedN, skipped := w.scanAndReport()
	if reportedN != 2 || skipped != 1 {
		t.Fatalf("扫描计数错误：reported=%d skipped=%d（期望 2/1）", reportedN, skipped)
	}
	if len(reported) != 2 {
		t.Fatalf("应上报 2 条，实际 %d", len(reported))
	}
	// 卷名必须如实带上（重试路由依赖它）
	joined := reported[0][0] + "|" + reported[1][0]
	if !strings.Contains(joined, "volA") || !strings.Contains(joined, "volB") {
		t.Fatalf("上报卷名丢失：%v", reported)
	}
}

// TestBlobReconcileWiring_IgnoresUnregisteredObject 锁定：不支持该能力的后端（非 baidupcs）注册时被静默忽略，
// 不会凭空获得"重试能力"（仅 baidu 后端启用）。
func TestBlobReconcileWiring_IgnoresUnregisteredObject(t *testing.T) {
	t.Parallel()
	w := newBlobReconcileWiring(nil)
	w.register("volX", struct{}{}) // 不实现 ReconcileCapable
	if err := w.retry(context.Background(), "volX", "r"); err == nil {
		t.Fatal("非能力对象注册后不得获得重试路由")
	}
}

// fakeQuotaSettable 记录注入的配额（实现 baidupcs.StagingQuotaSettable）。
type fakeQuotaSettable struct{ got syncpkg.StagingQuotaTracker }

func (f *fakeQuotaSettable) SetStagingQuota(t syncpkg.StagingQuotaTracker) { f.got = t }

// fakeQuotaTracker 是空实现（仅用于断言注入对象一致）。
type fakeQuotaTracker struct{}

func (fakeQuotaTracker) ReserveUsage(context.Context, int64) error { return nil }
func (fakeQuotaTracker) ReleaseUsage(int64)                        {}

// TestBlobReconcileWiring_InjectsDedicatedQuotaScope 锁定方案 A 的装配契约：
// 注册时收集"可注入配额"的卷能力，`setStagingQuota` 把所有已注册卷统一注入**同一个**
// 专用作用域 tracker（否则保留副本的占用不受配额约束）。
// 变异：register 不收集 settable / setStagingQuota 不遍历 ⇒ 本用例红。
func TestBlobReconcileWiring_InjectsDedicatedQuotaScope(t *testing.T) {
	t.Parallel()
	w := newBlobReconcileWiring(nil)
	capA := &fakeReconcileCap{}
	sqA := &fakeQuotaSettable{}
	sqB := &fakeQuotaSettable{}
	// 复用同一个 mock 结构承载两种能力（ReconcileCapable + StagingQuotaSettable）
	w.register("volA", struct {
		*capHolder
		*fakeQuotaSettable
	}{&capHolder{capA}, sqA})
	w.register("volB", struct {
		*capHolder
		*fakeQuotaSettable
	}{&capHolder{&fakeReconcileCap{}}, sqB})

	tr := fakeQuotaTracker{}
	w.setStagingQuota(tr)
	if sqA.got == nil || sqB.got == nil {
		t.Fatalf("两个卷都应被注入配额：A=%v B=%v", sqA.got, sqB.got)
	}
	if sqA.got != sqB.got {
		t.Fatal("各卷应注入**同一个**专用作用域 tracker（否则配额分片、无法整体约束）")
	}
	// nil ⇒ 跳过（不 panic、不改动既有）
	w.setStagingQuota(nil)
}

// capHolder 让 mock 同时满足 ReconcileCapable（复用既有 fakeReconcileCap）。
type capHolder struct{ *fakeReconcileCap }

func (c *capHolder) RetryBlobMD5Reconcile(ctx context.Context, k, p string) error {
	return c.fakeReconcileCap.RetryBlobMD5Reconcile(ctx, k, p)
}
func (c *capHolder) PendingReconcile() []baidupcs.PendingReconcile {
	return c.fakeReconcileCap.PendingReconcile()
}
func (c *capHolder) RemovePendingReconcile(p string) error {
	return c.fakeReconcileCap.RemovePendingReconcile(p)
}

// TestBlobReconcileWiring_ExistingScanRegistersIssue 锁定 2026-12-02 新增的存量路径：
// `scanUnreliablePlans` 把扫描到的 key 全部登记为事项（无副本 ⇒ 由执行器走 RepairOne）。
func TestBlobReconcileWiring_ExistingScanRegistersIssue(t *testing.T) {
	t.Parallel()
	var got [][2]string
	w := newBlobReconcileWiring(func(volume, rel, localCopy string) {
		got = append(got, [2]string{volume, rel})
	})
	capA := &fakeReconcileCap{scanKeys: []string{"jav/x.bin", "jav/y.bin"}}
	w.register("volA", capA)

	n := w.scanUnreliablePlans(context.Background(), []reconcileScanPlan{{Volume: "volA", Prefix: "jav", Via: "volA"}})
	if n != 2 {
		t.Fatalf("应登记 2 条，实际 %d", n)
	}
	if len(got) != 2 || got[0][1] != "jav/x.bin" || got[1][1] != "jav/y.bin" {
		t.Fatalf("登记的 key 不符：%v", got)
	}
	if got[0][2-1] != "jav/x.bin" {
		t.Fatalf("volume/rel 错位：%v", got)
	}
}

// TestBlobReconcileWiring_SkipsWhenNoPrefix 锁定「不猜卷根」：
// 卷没有显式扫描前缀 ⇒ 不触发扫描（避免扫错子树/误登记）。
func TestBlobReconcileWiring_SkipsWhenNoPrefix(t *testing.T) {
	t.Parallel()
	capA := &fakeReconcileCap{scanKeys: []string{"jav/x.bin"}}
	w := newBlobReconcileWiring(nil)
	w.register("volA", capA)

	if n := w.scanUnreliablePlans(context.Background(), nil); n != 0 {
		t.Fatalf("未配置前缀不得扫描，实际登记 %d 条", n)
	}
}

// TestBlobReconcileWiring_PlanScanSupportsWrapperSource 锁定 P2 执行侧：
// 计划里的 Via（配置来源卷）与执行卷不同时，仍按**执行卷**取能力，并在日志/登记上
// 保留来源信息（配在 secretdata 上时执行卷是底层 baidupcs 卷）。
func TestBlobReconcileWiring_PlanScanSupportsWrapperSource(t *testing.T) {
	t.Parallel()
	var got [][2]string
	capBase := &fakeReconcileCap{scanKeys: []string{"s/ctr0/AAA"}}
	w := newBlobReconcileWiring(func(volume, rel, _ string) {
		got = append(got, [2]string{volume, rel})
	})
	w.register("mydisk", capBase) // 只有底层卷有修复能力

	n := w.scanUnreliablePlans(context.Background(), []reconcileScanPlan{
		{Volume: "mydisk", Prefix: "s/ctr0", Via: "vault"},
	})
	if n != 1 {
		t.Fatalf("应登记 1 条，实际 %d", n)
	}
	if len(got) != 1 || got[0][0] != "mydisk" || got[0][1] != "s/ctr0/AAA" {
		t.Fatalf("事项必须归属执行卷（mydisk），实际：%v", got)
	}
}

// TestBlobReconcileWiring_SkipsVolumeWithoutCapability 锁定 P0「不再静默」：
// 计划指向的卷没注册修复能力 ⇒ 跳过（只 Warn，不 panic、不误登记）。
func TestBlobReconcileWiring_SkipsVolumeWithoutCapability(t *testing.T) {
	t.Parallel()
	w := newBlobReconcileWiring(nil)
	n := w.scanUnreliablePlans(context.Background(), []reconcileScanPlan{
		{Volume: "noCap", Prefix: "jav", Via: "noCap"},
	})
	if n != 0 {
		t.Fatalf("无能力卷不得登记，实际 %d", n)
	}
}
