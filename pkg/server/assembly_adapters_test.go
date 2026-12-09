// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// assembly_adapters_test.go 钉住**装配层薄适配与访问器**的行为（此前零覆盖）：
//   - Handlers 只读访问器 / setter（装配层与 xfer listener 的唯一取用入口）；
//   - sync 配额适配器（syncmgr.QuotaStore 的两个实现）与租户解析注入点；
//   - backupQuotaFS 的三本账透传（scope/pool/持久账本）+ backupReservation 的
//     预留/对账/回退语义。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/backupview"

	"github.com/cocomhub/sproxy/pkg/server/clustercoord"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// TestHandlers_AssemblyAccessors 钉住装配层取用入口：setter 写入后 getter 必须返回同一实例
// （装配层据此把同一实例注入多个子系统，如 AI 洞察器与事件消费端）。
func TestHandlers_AssemblyAccessors(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()

	if h.AlertEngine() != nil {
		t.Fatal("未注入 alertEngine 时应返回 nil")
	}
	if h.AIInsight() != nil {
		t.Fatal("未注入 aiInsight 时应返回 nil")
	}
	ai := NewAIInsightWithGate(nil)
	h.SetAIInsight(ai)
	if h.AIInsight() != ai {
		t.Fatal("SetAIInsight 后 AIInsight 应返回同一实例")
	}
	priv := NewAIPrivacy(false, nil, testLogger())
	h.SetAIPrivacy(priv)
	if h.aiPrivacy != priv {
		t.Fatal("SetAIPrivacy 应写入 aiPrivacy")
	}
	nr := clustercoord.NewNodeRegistry(nil, testLogger())
	h.SetNodeRegistry(nr)
	if h.nodeRegistry != nr {
		t.Fatal("SetNodeRegistry 应写入 nodeRegistry")
	}
	if h.Metrics() == nil {
		t.Fatal("buildVolSetHandlers 已装配 metrics，Metrics() 不应为 nil")
	}
	if h.eventBus() == nil {
		t.Fatal("EventsBus 应懒建（非 nil）")
	}
	if h.FileService() == nil {
		t.Fatal("FileService 应懒装配（非 nil）")
	}
	if h.PrivacyRoot() == nil {
		t.Fatal("已装配 tenants 时 PrivacyRoot 应非 nil")
	}
	if dir := h.InsightCacheDir(); dir == "" {
		t.Fatal("已装配 tenants 时 InsightCacheDir 应非空")
	}
	// SetVectorStore 转发给文件服务域（未装配向量索引 ⇒ 只要求不 panic 且服务已就绪）。
	h.SetVectorStore(nil)
	if h.FileService() == nil {
		t.Fatal("SetVectorStore 后 FileService 仍应可用")
	}
	if h.AIEventConsumer() != nil {
		t.Fatal("未注入 aiEventConsumer 时应返回 nil")
	}
	h.SetAIEventConsumer(nil)
	if BackgroundContext() == nil {
		t.Fatal("BackgroundContext 不应返回 nil")
	}

	// 未装配 tenants：两个卷根访问器必须 fail-closed 返回零值（不 panic、不回落全局根）。
	empty := &Handlers{}
	if empty.PrivacyRoot() != nil {
		t.Fatal("未装配 tenants 时 PrivacyRoot 应为 nil")
	}
	if empty.InsightCacheDir() != "" {
		t.Fatal("未装配 tenants 时 InsightCacheDir 应为空")
	}
}

// TestHandlers_DeniedTenantQuota 钉住超售 fail-closed 载体：上限 1 字节 ⇒ 任何非零预留失败，
// 建树本身不因 I1 失败（所有节点上限 0 = 不限制）。
func TestHandlers_DeniedTenantQuota(t *testing.T) {
	t.Parallel()
	h := &Handlers{logger: testLogger(), backup: &backupview.Service{}}
	s, buckets := h.deniedTenantQuota()
	if s == nil || len(buckets) != len(quotaBucketNames) {
		t.Fatalf("拒写配额树装配不完整: scope=%v buckets=%d", s, len(buckets))
	}
	if _, err := s.TryReserve(2); err == nil {
		t.Fatal("上限 1 字节的拒写树必须拒绝 2 字节预留")
	}
	if _, err := s.TryReserve(1); err != nil {
		t.Fatalf("1 字节预留应成功（上限 1）: %v", err)
	}
	if buckets["user"] == nil {
		t.Fatal("拒写树必须挂载 user 桶")
	}
}

// TestHandlers_StagingQuotaTrackerFor 钉住导出适配：同一 owner 复用同一 tracker（跨请求
// ReleaseUsage 广播才能唤醒等待者），未装配 globalPool ⇒ nil（零回归）。
func TestHandlers_StagingQuotaTrackerFor(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()

	tr := h.StagingQuotaTrackerFor("alice")
	if tr == nil {
		t.Fatal("已装配 globalPool 时 StagingQuotaTrackerFor 应非 nil")
	}
	if again := h.StagingQuotaTrackerFor("alice"); again != tr {
		t.Fatal("同一 owner 必须复用同一 staging tracker")
	}
	if other := h.StagingQuotaTrackerFor("bob"); other == tr {
		t.Fatal("不同 owner 必须使用独立 tracker")
	}

	none := &Handlers{}
	if got := none.StagingQuotaTrackerFor("alice"); got != nil {
		t.Fatal("未装配 globalPool 时应返回 nil")
	}
}

// TestScopeQuotaAdapter_SingleCounter 钉住 per-owner Scope 适配为单计数器语义：
// TryReserve 立即 Commit（预留转已用）、Release 扣减、Usage/MaxBytes 与 Scope 同源。
func TestScopeQuotaAdapter_SingleCounter(t *testing.T) {
	t.Parallel()
	pool := quota.NewPool(100)
	sc := pool.Scope("/tenant/alice", 100)
	a := scopeQuotaAdapter{scope: sc}
	if err := a.TryReserve(10, 0); err != nil {
		t.Fatalf("TryReserve: %v", err)
	}
	if got := a.Usage(); got != 10 {
		t.Fatalf("Usage=%d want 10（预留应已 Commit）", got)
	}
	if got := a.MaxBytes(); got != 100 {
		t.Fatalf("MaxBytes=%d want 100", got)
	}
	a.Release(10, 0)
	if got := a.Usage(); got != 0 {
		t.Fatalf("Release 后 Usage=%d want 0", got)
	}
	if err := a.TryReserve(101, 0); err == nil {
		t.Fatal("超过 Scope 上限的预留必须失败")
	}
}

// TestSyncQuotaAdapter_GlobalLedger 钉住全局账本回退适配（globalPool 未装配时的旧行为）。
func TestSyncQuotaAdapter_GlobalLedger(t *testing.T) {
	t.Parallel()
	sm := capacity.NewStorageManager(t.TempDir(), 100, nil, testLogger())
	t.Cleanup(sm.Stop)
	a := syncQuotaAdapter{sm: sm}
	if err := a.TryReserve(10, int(capacity.CategoryCloud)); err != nil {
		t.Fatalf("TryReserve: %v", err)
	}
	if got := a.Usage(); got != 10 {
		t.Fatalf("Usage=%d want 10", got)
	}
	if got := a.MaxBytes(); got != 100 {
		t.Fatalf("MaxBytes=%d want 100", got)
	}
	a.Release(10, int(capacity.CategoryCloud))
	if got := a.Usage(); got != 0 {
		t.Fatalf("Release 后 Usage=%d want 0", got)
	}
}

// TestHandlers_SyncWiringAdapters 钉住 syncmgr 注入点：配额解析器按 owner 路由到 user 桶
// Scope（未装配时回退全局账本）、租户根/物理口径解析器、租户列表来源。
func TestHandlers_SyncWiringAdapters(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	cfg.OwnerQuotas = map[string]ByteSize{"alice": ByteSize(1000)}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()

	store := h.SyncQuotaStore()
	if store == nil {
		t.Fatal("SyncQuotaStore 不应为 nil")
	}
	if got := store("alice"); got == nil {
		t.Fatal("alice 的配额存储不应为 nil")
	} else if _, ok := got.(scopeQuotaAdapter); !ok {
		t.Fatalf("已装配配额时应返回 scopeQuotaAdapter, got %T", got)
	}
	if sc := h.SyncQuotaScope()("alice"); sc == nil {
		t.Fatal("SyncQuotaScope 应解析出 user 桶 Scope")
	}
	if sc := h.SyncScopeFor()("alice", "user/a.bin"); sc == nil {
		t.Fatal("SyncScopeFor 应解析出文件级 Scope")
	}
	if fsys, ok := h.SyncTenantRootFS("alice"); !ok || fsys == nil {
		t.Fatal("SyncTenantRootFS 应返回租户根 FS")
	}
	// 明文卷：记账口径恒等 ⇒ 返回 nil（不折算），与 pkg/files.RootPhysSizer 同源。
	if phys := h.SyncTenantPhysSize("alice"); phys != nil {
		t.Fatalf("明文卷 SyncTenantPhysSize 应为 nil（恒等）, got %v", phys(7))
	}
	resolver := h.SyncTenantResolver()
	if resolver == nil {
		t.Fatal("SyncTenantResolver 不应为 nil")
	}
	userRoot, metaDir, ok := resolver("alice")
	if !ok || userRoot == "" || metaDir == "" {
		t.Fatalf("租户根解析失败: (%q,%q,%v)", userRoot, metaDir, ok)
	}
	if list := h.SyncTenantList(); list == nil || len(list()) == 0 {
		t.Fatal("SyncTenantList 应返回租户名列表（含 anonymous）")
	}

	// 未装配：fail-closed（nil / ok=false），绝不回落全局根。
	empty := &Handlers{}
	if _, ok := empty.SyncTenantRootFS("alice"); ok {
		t.Fatal("未装配 tenants 时 SyncTenantRootFS 必须 ok=false")
	}
	if empty.SyncTenantPhysSize("alice") != nil {
		t.Fatal("未装配 tenants 时 SyncTenantPhysSize 必须为 nil")
	}
	if got := empty.SyncQuotaStore()("alice"); got == nil {
		t.Fatal("未装配配额时 SyncQuotaStore 应回退全局账本适配器（非 nil）")
	}
}
