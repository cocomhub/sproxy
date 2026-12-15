// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// quota_reconcile_test.go 验证 P4 任务 17 启动对账：Scope 是纯内存账本，重启后磁盘既有
// 文件占用不计入 Scope → 租户上限与全局 MaxStorageBytes 在上传路径不生效（欠计/失守）。
// ScanAndRecalculate + reconcileQuotaScopes 把磁盘按租户桶归集校准进对应 Scope（Adjust）。

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func TestScanAndRecalculate_ReconcilesTenantScopes(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)

	// 模拟"重启后"磁盘既有占用（Scope 内存账本为 0）：
	// alice: user 60 + cloud 40；bob: user 20。
	mustWriteFile(t, filepath.Join(env.root, "alice", "user", "f.txt"), 60)
	mustWriteFile(t, filepath.Join(env.root, "alice", "cloud", "t1", "c.bin"), 40)
	mustWriteFile(t, filepath.Join(env.root, "bob", "user", "b.txt"), 20)

	sm := capacity.NewStorageManager(env.root, 1024*1024, nil, testLogger())
	sm.SetReconciler(env.h.reconcileQuotaScopes)
	if err := sm.ScanAndRecalculate(); err != nil {
		t.Fatalf("ScanAndRecalculate: %v", err)
	}

	// alice Scope 校准到磁盘总占用（user+cloud）。
	if got := env.h.quotaFor("alice").Usage(); got != 100 {
		t.Fatalf("alice Scope Usage()=%d want 100（重启后不回溯）", got)
	}
	m := env.h.quotaFor("alice").UsageByBucket()
	if got := m["/tenant/alice/user"]; got != 60 {
		t.Fatalf("alice user 桶 = %d want 60", got)
	}
	if got := m["/tenant/alice/cloud"]; got != 40 {
		t.Fatalf("alice cloud 桶 = %d want 40", got)
	}
	// bob Scope 校准。
	if got := env.h.quotaFor("bob").Usage(); got != 20 {
		t.Fatalf("bob Scope Usage()=%d want 20", got)
	}
	// globalPool 聚合 = 全部租户占用（父链聚合）。
	if got := env.h.globalPool.Usage(); got != 120 {
		t.Fatalf("globalPool Usage()=%d want 120（父链聚合）", got)
	}
}

// TestScanAndRecalculate_MetaReconcilesQuotaScope 验证 meta 桶磁盘字节经扫描归集后校准进
// meta 子 Scope 并沿父链聚合。留在本包（而非随 StorageManager 迁往 pkg/storage/capacity）：
// 它断言的是 **pkg/server 的 reconcileQuotaScopes / quota Scope 装配**（StorageManager 只是驱动器），
// 且依赖本包装配层测试基座 newOwnerEnv（子包不能反向导入 pkg/server）。
func TestScanAndRecalculate_MetaReconcilesQuotaScope(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)

	// 磁盘既有 meta 账本 + 用户文件（重启后 Scope 不回溯）：alice meta/sync 12 + user 60。
	mustWriteFile(t, filepath.Join(env.root, "alice", "meta", "sync", "task.json"), 12)
	mustWriteFile(t, filepath.Join(env.root, "alice", "user", "f.txt"), 60)

	sm := capacity.NewStorageManager(env.root, 1024*1024, nil, testLogger())
	sm.SetReconciler(env.h.reconcileQuotaScopes)
	if err := sm.ScanAndRecalculate(); err != nil {
		t.Fatalf("ScanAndRecalculate: %v", err)
	}

	// meta 校准进 meta 子 Scope，并沿父链聚合到租户 Scope 与 globalPool。
	if got := env.h.quotaFor("alice").Usage(); got != 72 {
		t.Fatalf("alice Scope Usage()=%d want 72（user 60 + meta 12）", got)
	}
	m := env.h.quotaFor("alice").UsageByBucket()
	if got := m["/tenant/alice/meta"]; got != 12 {
		t.Fatalf("alice meta 桶 = %d want 12（reconcile 校准到磁盘 meta 字节）", got)
	}
	if got := m["/tenant/alice/user"]; got != 60 {
		t.Fatalf("alice user 桶 = %d want 60", got)
	}
	if got := env.h.globalPool.Usage(); got != 72 {
		t.Fatalf("globalPool Usage()=%d want 72（父链聚合含 meta）", got)
	}
}

func TestScanAndRecalculate_SkipsInFlightReservation(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)

	// 磁盘已有 alice cloud partial 30；Scope 上有在途预留 100（未 Commit，如云任务下载中）。
	mustWriteFile(t, filepath.Join(env.root, "alice", "cloud", "t1", "c.bin.partial"), 30)
	scope := env.h.quotaBucketFor("alice", "cloud")
	if scope == nil {
		t.Fatal("quotaBucketFor(alice, cloud)=nil")
	}
	rr, err := scope.TryReserve(100)
	if err != nil {
		t.Fatal(err)
	}
	// 未 Commit：reserved=100，committed=0。

	sm := capacity.NewStorageManager(env.root, 1024*1024, nil, testLogger())
	sm.SetReconciler(env.h.reconcileQuotaScopes)
	if err := sm.ScanAndRecalculate(); err != nil {
		t.Fatalf("ScanAndRecalculate: %v", err)
	}

	// 在途预留桶跳过校准：committed 仍为 0（不把 reserved 的 partial 双计）。
	if got := scope.Usage(); got != 0 {
		t.Fatalf("cloud 桶 committed=%d want 0（在途预留跳过校准）", got)
	}
	// 预留仍在（Commit 后可正常对账到磁盘实际）。
	rr.Release()
}

// TestRegisterRoutes_StartupReconcilesQuotaScopes 验证 RegisterRoutes 启动装配后：
// 磁盘既有占用（重启前已落盘）按租户桶校准进 per-tenant Scope（重启后 Scope 不回溯），
// 且 StorageManager 扫描的是 storage_root（而非 storage_root，二者在 storage_root 配置下不同）。
func TestRegisterRoutes_StartupReconcilesQuotaScopes(t *testing.T) {
	t.Parallel()
	storageRoot := t.TempDir()
	// 预置磁盘占用：anonymous/user/a.txt 50 + anonymous/cloud/t1/c.bin 30。
	mustWriteFile(t, filepath.Join(storageRoot, "anonymous", "user", "a.txt"), 50)
	mustWriteFile(t, filepath.Join(storageRoot, "anonymous", "cloud", "t1", "c.bin"), 30)

	cfg := Default()
	cfg.StorageRoot = storageRoot
	cfg.MaxStorageBytes = 1024 * 1024
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(cfg)
	mux := http.NewServeMux()
	h := RegisterRoutes(t.Context(), RegisterRoutesOpts{
		Mux: mux, CfgPtr: &cfgPtr, Version: "t", BuildAt: "t",
		Logger: testLogger(), AuditLogger: testLogger(),
	})
	t.Cleanup(func() { _ = h.Close() })

	if got := h.quotaFor("anonymous").Usage(); got != 80 {
		t.Fatalf("启动对账后 anonymous Usage()=%d want 80（重启不回溯）", got)
	}
	m := h.quotaFor("anonymous").UsageByBucket()
	if got := m["/tenant/anonymous/user"]; got != 50 {
		t.Fatalf("anonymous user 桶 = %d want 50", got)
	}
	if got := m["/tenant/anonymous/cloud"]; got != 30 {
		t.Fatalf("anonymous cloud 桶 = %d want 30", got)
	}
	if got := h.globalPool.Usage(); got != 80 {
		t.Fatalf("globalPool Usage()=%d want 80（父链聚合）", got)
	}
}

// TestRegisterRoutes_StartupReconcilesQuotaScopes_WithBucketLimits 验证（审查 D）startup
// 装配 bucket_limits 回归：
//  1. RegisterRoutes 装配后按 BucketLimits 建精确路径子 Scope（quotaBucketFor 命中、
//     MaxBytes=100），不因子目录未发生任何写而缺失；
//  2. 写路径超子目录上限（user/videos/hd 100B）但满足租户总上限（OwnerQuotas 200）→ 200
//     （写路径仍按 user 桶聚合，不被 bucket_limits 子 Scope 截断）；
//  3. 写路径超租户总上限 → 507（owner 兜底仍生效），且 user 桶不泄漏。
func TestRegisterRoutes_StartupReconcilesQuotaScopes_WithBucketLimits(t *testing.T) {
	t.Parallel()
	storageRoot := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = storageRoot
	cfg.MaxStorageBytes = 1024 * 1024
	cfg.OwnerQuotas = map[string]ByteSize{"anonymous": 200}
	cfg.BucketLimits = map[string]ByteSize{"user/videos/hd": 100}
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(cfg)
	mux := http.NewServeMux()
	h := RegisterRoutes(t.Context(), RegisterRoutesOpts{
		Mux: mux, CfgPtr: &cfgPtr, Version: "t", BuildAt: "t",
		Logger: testLogger(), AuditLogger: testLogger(),
		// 测试瞬态：配额排队等待上限压到最小（配额不足的用例不白等 30s；生产恒 0 = 30s 默认）。
		QuotaWaitTimeout: 50 * time.Millisecond,
	})
	t.Cleanup(func() { _ = h.Close() })

	// 1) bucket_limits 精确路径子 Scope 已装配（startup 回归）：非 nil、上限 100。
	subScope := h.quotaBucketFor("anonymous", "user/videos/hd")
	if subScope == nil {
		t.Fatal("RegisterRoutes 装配后 quotaBucketFor(anonymous, user/videos/hd)=nil（bucket_limits 未装配？）")
	}
	if got := subScope.MaxBytes(); got != 100 {
		t.Fatalf("bucket_limits 子目录 Scope MaxBytes=%d want 100", got)
	}

	// 写路径 mux（注入 actor）。
	umux := actorUploadDeleteMux(h, "anonymous")

	// 2) 上传 140 字节（>子目录上限 100，但 140<租户总上限 200）→ 200（写路径不截断）。
	code, resp := uploadAsPath(t, umux, "user/videos/hd/big.txt", bytes.Repeat([]byte("a"), 140))
	if code != http.StatusOK {
		t.Fatalf("超子目录上限但满足租户总上限应 200, got %d: %s", code, resp)
	}
	if got := h.quotaBucketFor("anonymous", "user").Usage(); got != 140 {
		t.Fatalf("上传 140 后 user 桶 Usage()=%d want 140", got)
	}

	// 3) 再上传 140 字节 → user 桶累计 280 > 租户总上限 200 → 507（owner 兜底仍生效）。
	code2, resp2 := uploadAsPath(t, umux, "user/videos/hd/big2.txt", bytes.Repeat([]byte("b"), 140))
	if code2 != http.StatusInsufficientStorage {
		t.Fatalf("累计超租户总上限应 507, got %d: %s", code2, resp2)
	}
	if got := h.quotaBucketFor("anonymous", "user").Usage(); got != 140 {
		t.Fatalf("507 后 user 桶 Usage()=%d want 140（不泄漏）", got)
	}
	if got := h.quotaBucketFor("anonymous", "user").Reserved(); got != 0 {
		t.Fatalf("507 后 user 桶 Reserved()=%d want 0（不泄漏）", got)
	}
	// 写路径不接入子 Scope：子目录子 Scope 始终未记账（0）。
	if got := subScope.Usage(); got != 0 {
		t.Fatalf("写路径不应接入子目录子 Scope（Usage()=%d want 0）", got)
	}
}

// mustWriteFile 写 size 字节的文件到 path（自动建目录）。
func mustWriteFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestReconcile_Subdir_NoDoubleCount 验证 bucket_limits 子目录 reconcile 防双计：
// 磁盘按段树归集功能桶总量 + 子目录键，先深后浅校准——user 桶收敛到磁盘总量、
// 子目录收敛到各自磁盘字节，祖先不双计（扫描后 Scope Usage 与磁盘一致）。
func TestReconcile_Subdir_NoDoubleCount(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)
	cfg := env.h.cfgPtr.Load()
	cfg.BucketLimits = map[string]ByteSize{"user/videos/hd": 100, "user/videos/4k": 100}
	cfg.OwnerQuotas = map[string]ByteSize{"alice": 500}
	env.h.cfgPtr.Store(cfg)

	// 磁盘既有占用（模拟重启后）：user/videos/hd 30 + user/videos/4k 40 + user 根 50 = 120。
	mustWriteFile(t, filepath.Join(env.root, "alice", "user", "videos", "hd", "a.mkv"), 30)
	mustWriteFile(t, filepath.Join(env.root, "alice", "user", "videos", "4k", "b.mkv"), 40)
	mustWriteFile(t, filepath.Join(env.root, "alice", "user", "root.txt"), 50)

	sm := capacity.NewStorageManager(env.root, 1024*1024, nil, testLogger())
	sm.SetReconciler(env.h.reconcileQuotaScopes)
	if err := sm.ScanAndRecalculate(); err != nil {
		t.Fatalf("ScanAndRecalculate: %v", err)
	}

	// 功能桶 user 收敛到磁盘总量 120。
	if got := env.h.quotaBucketFor("alice", "user").Usage(); got != 120 {
		t.Fatalf("user 桶 Usage()=%d want 120（磁盘总量）", got)
	}
	// 子目录各自收敛（不双计到父）。
	if got := env.h.quotaBucketFor("alice", "user/videos/hd").Usage(); got != 30 {
		t.Fatalf("hd 子目录 Usage()=%d want 30", got)
	}
	if got := env.h.quotaBucketFor("alice", "user/videos/4k").Usage(); got != 40 {
		t.Fatalf("4k 子目录 Usage()=%d want 40", got)
	}
	// 租户聚合不双计：= 磁盘总量 120。
	if got := env.h.quotaFor("alice").Usage(); got != 120 {
		t.Fatalf("租户 Usage()=%d want 120（user 120=hd30+4k40+root50，无双计）", got)
	}
	// 未配置前缀不建键（user/music 文件不归到任何子目录键）。
	if got := env.h.quotaBucketFor("alice", "user/videos").Usage(); got != 70 {
		t.Fatalf("user/videos 中间层 Usage()=%d want 70（=hd30+4k40 聚合）", got)
	}
}

// TestReconcile_Subdir_SkipPropagates 验证子层在途预留时父层整体跳过（双计保护）：
// user/videos/hd 有未 Commit 预留 → 该键及其父链（user）跳过校准，Scope 保持预留前状态。
func TestReconcile_Subdir_SkipPropagates(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)
	cfg := env.h.cfgPtr.Load()
	cfg.BucketLimits = map[string]ByteSize{"user/videos/hd": 100}
	cfg.OwnerQuotas = map[string]ByteSize{"alice": 500}
	env.h.cfgPtr.Store(cfg)

	// 磁盘已有 hd 30；Scope 上有 hd 在途预留 20（未 Commit）。
	mustWriteFile(t, filepath.Join(env.root, "alice", "user", "videos", "hd", "a.mkv"), 30)
	hd := env.h.quotaBucketFor("alice", "user/videos/hd")
	rr, err := hd.TryReserve(20)
	if err != nil {
		t.Fatal(err)
	}

	sm := capacity.NewStorageManager(env.root, 1024*1024, nil, testLogger())
	sm.SetReconciler(env.h.reconcileQuotaScopes)
	if err := sm.ScanAndRecalculate(); err != nil {
		t.Fatalf("ScanAndRecalculate: %v", err)
	}

	// 子层在途预留 → hd 与 user 均跳过校准（不把 reserved partial 双计为 committed）；
	// hd committed 仍 0，user committed 仍 0。
	if got := hd.Usage(); got != 0 {
		t.Fatalf("hd Usage()=%d want 0（在途预留跳过）", got)
	}
	if got := env.h.quotaBucketFor("alice", "user").Usage(); got != 0 {
		t.Fatalf("user Usage()=%d want 0（子层 skip 传播到父层）", got)
	}
	if got := hd.Reserved(); got != 20 {
		t.Fatalf("hd Reserved()=%d want 20（预留保留）", got)
	}
	rr.Release()
}

// truthReportingFS 包装 extFS，实现 TrueUsageReporter（固定真值）：验证对账把账本
// （LedgerCounter）收敛到物理真值（评审 S2 接线——此前仅 pool 收敛、账本仍逻辑口径）。
type truthReportingFS struct {
	*extFS
	truth int64
}

func (f *truthReportingFS) TrueUsage() (int64, bool)          { return f.truth, true }
func (f *truthReportingFS) TrueSize(rel string) (int64, bool) { return 0, false }

// TestReconcile_CorrectsLedgerToTruth 对账周期把账本收敛到真值：逻辑记账 1000、
// 物理真值 5000（如加密卷 pad 膨胀）⇒ reconcile 后 `LedgerCounter.Used()` 必须为 5000
// （此前只调 `pool.Adjust`，账本查询/强制面仍逻辑口径 ⇒ 展示与强制漂移）。
func TestReconcile_CorrectsLedgerToTruth(t *testing.T) {
	t.Parallel()
	typ := fmt.Sprintf("truth-ext-%d", time.Now().UnixNano())
	truth := &truthReportingFS{extFS: &extFS{files: map[string]string{}}, truth: 5000}
	registry.RegisterBackend(typ, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		return &fsBackend{fs: truth}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })

	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{
		{Name: "main", Root: cfg.StorageRoot},
		{Name: "ext", Type: typ, VolCapacity: ByteSize(10000)},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeSvc()
	be := h.volSet.External("ext")
	if be == nil {
		t.Fatal("ext 未装配")
	}
	ctx := context.Background()
	if err := be.FS().WriteFile(ctx, storage.LogicalKey{}, "a.bin", strings.NewReader(strings.Repeat("x", 1000)), 1000, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	lc := h.volumeLedgerCounter("", "ext")
	if lc == nil {
		t.Fatal("ext 账本不可达")
	}
	if got := lc.Used(); got != 1000 {
		t.Fatalf("逻辑记账 Used=%d, want 1000", got)
	}
	// 对账：账本收敛到真值 5000（池与账本同收敛）。
	h.reconcileVolumes(map[string]map[string]map[string]int64{
		"ext": {"": {"user": 1000}},
	})
	if got := lc.Used(); got != 5000 {
		t.Fatalf("对账后账本 Used=%d, want 5000（评审 S2：账本必须收敛到真值）", got)
	}
	// 池同源收敛。
	if got := h.volSet.Pool("ext").Usage(); got != 5000 {
		t.Fatalf("对账后池 Usage=%d, want 5000", got)
	}
}
