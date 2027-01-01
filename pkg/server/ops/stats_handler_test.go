// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// stats_handler_test.go 锁定 /api/stats 落到 ops 后的两条契约（Phase 6 / 判据 52）：
//   1. **不完整必须可见**：遍历有跳过 / 磁盘统计失败 ⇒ partial + 原因；
//   2. 未注入 StorageMgr ⇒ 直接出结果（200），已注入且未完成首扫 ⇒ 503。

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// TestApplyStatsPartial_MarksReasons 锁定纯函数的措辞与两种原因（skipped / diskErr）。
func TestApplyStatsPartial_MarksReasons(t *testing.T) {
	t.Parallel()
	clean := &StatsResponse{}
	ApplyStatsPartial(clean, 0, nil)
	if clean.Partial {
		t.Fatal("无跳过且磁盘正常 ⇒ 不得标 partial")
	}

	skipped := &StatsResponse{}
	ApplyStatsPartial(skipped, 3, nil)
	if !skipped.Partial || len(skipped.PartialReasons) != 1 {
		t.Fatalf("遍历跳过必须标 partial 且给原因: %+v", skipped)
	}

	disk := &StatsResponse{}
	ApplyStatsPartial(disk, 0, errors.New("disk boom"))
	if !disk.Partial || len(disk.PartialReasons) != 1 {
		t.Fatalf("磁盘失败必须标 partial 且给原因: %+v", disk)
	}

	ApplyStatsPartial(nil, 1, errors.New("x")) // nil 安全：不 panic
}

// TestStatsView_HandleStats_OK 锁定：最小装配（无 storageMgr × 有 config × 有租户根）⇒ 200，
// 且响应字段来自磁盘遍历（user 桶 1 个文件）。
func TestStatsView_HandleStats_OK(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	userDir := filepath.Join(root, storage.AnonymousOwner, "user")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg := config.Default()
	cfg.StorageRoot = root

	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
	})
	req := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	rec := httptest.NewRecorder()
	svc.HandleStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp StatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if resp.DiskUsage.TotalFiles < 1 || resp.DiskUsage.TotalSize < 5 {
		t.Fatalf("应统计到 user 桶文件（a.txt 5B），got %+v", resp.DiskUsage)
	}
	if resp.DiskUsage.StorageRoot != root {
		t.Fatalf("storage_root=%q，want %q", resp.DiskUsage.StorageRoot, root)
	}
}

// TestStatsView_HandleStats_OwnerScopedQuota 锁定：owner 非空且注入 quota 作用域 ⇒
// 分类用量取 scope 的桶归集（不泄跨租户）。
func TestStatsView_HandleStats_OwnerScopedQuota(t *testing.T) {
	t.Parallel()
	scope := quota.NewPool(1<<20).Scope("/tenant/alice", 1<<20)
	scope.Adjust(0, 1234)

	cfg := config.Default()
	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
		QuotaFor:          func(owner string) *quota.Scope { return scope },
	})
	req := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	svc.HandleStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp StatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if resp.StorageUsage != 1234 {
		t.Fatalf("storage_usage=%d，want 1234（来自 owner 的 quota scope）", resp.StorageUsage)
	}
}

// TestStatsView_AdminAggregates 锁定 admin（空 owner）分支：globalPool 权威 ⇒ 分类用量与
// max_storage_bytes 都取自池（此前 `fillAdminStatsUsage` 13.3% / `fillMaxBytes` 50%）。
func TestStatsView_AdminAggregates(t *testing.T) {
	t.Parallel()
	pool := quota.NewPool(4096)
	pool.Scope("/tenant/user/cloud", 4096).Adjust(0, 1024)
	cfg := config.Default()
	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
		GlobalPool:        func() *quota.Pool { return pool },
	})
	rec := httptest.NewRecorder()
	svc.HandleStats(rec, httptest.NewRequest(http.MethodGet, "/api/stats", nil)) // 空 owner = admin
	if rec.Code != http.StatusOK {
		t.Fatalf("admin stats 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp StatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if resp.MaxStorageBytes != 4096 {
		t.Fatalf("max_storage_bytes=%d，want 4096（来自 globalPool）", resp.MaxStorageBytes)
	}
	if resp.StorageUsage != 1024 {
		t.Fatalf("storage_usage=%d，want 1024（globalPool.Usage）", resp.StorageUsage)
	}
}

// TestStatsView_StorageMgrFallback 锁定无 globalPool 时的 storageMgr 回退（分类与上限都取自
// 存储管理器）。
func TestStatsView_StorageMgrFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mgr := capacity.NewStorageManager(dir, 8192, nil, slog.New(slog.DiscardHandler))
	t.Cleanup(mgr.Stop)
	if err := mgr.TryReserve(512, capacity.CategoryUserFiles); err != nil {
		t.Fatalf("TryReserve: %v", err)
	}
	cfg := config.Default()
	cfg.StorageRoot = dir
	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
		StorageMgr:        func() *capacity.StorageManager { return mgr },
	})
	rec := httptest.NewRecorder()
	svc.HandleStats(rec, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin stats 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp StatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if resp.MaxStorageBytes != 8192 || resp.StorageUsage != 512 || resp.StorageUserFiles != 512 {
		t.Fatalf("storageMgr 回退不符: max=%d usage=%d user=%d", resp.MaxStorageBytes, resp.StorageUsage, resp.StorageUserFiles)
	}
}

// TestStatsView_UnscannedStorage503 锁定：已注入 StorageMgr 但**尚未完成首次扫描**
// （LastScanTime 为 nil）⇒ 503（不能把「还不会算」当成「用量为 0」）。
func TestStatsView_UnscannedStorage503(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.StorageRoot = t.TempDir()
	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
		StorageMgr:        func() *capacity.StorageManager { return &capacity.StorageManager{} },
	})
	rec := httptest.NewRecorder()
	svc.HandleStats(rec, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未完成首扫应 503，got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestNewUsageReport_NoStoreIs400 锁定计量报告端点：未装配用量台账 ⇒ 400「usage 未启用」
// （构造器 + nil-Service 分支此前 0 覆盖）。
func TestNewUsageReport_NoStoreIs400(t *testing.T) {
	t.Parallel()
	svc := NewUsageReport(UsageReportDeps{})
	if svc == nil {
		t.Fatal("NewUsageReport 不得返回 nil")
	}
	rec := httptest.NewRecorder()
	svc.HandleReport(rec, httptest.NewRequest(http.MethodGet, "/api/usage/report", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未启用应 400，got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestStatsView_OwnerWithoutQuotaFallsBackToWalk 锁定 owner 非空但**无 quota 作用域**时的
// 回退：走磁盘遍历分类（`fillOwnerStatsUsage` 的回退分支，此前未覆盖）。
func TestStatsView_OwnerWithoutQuotaFallsBackToWalk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	userDir := filepath.Join(root, "alice", "user")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "a.bin"), []byte("12345"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	cfg := config.Default()
	cfg.StorageRoot = root
	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
		TenantFor:         func(string) *storage.Tenant { return nil }, // 租户不可用 ⇒ 走路径派生
		QuotaFor:          func(string) *quota.Scope { return nil },    // 无 quota ⇒ 回退磁盘遍历
	})
	req := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	svc.HandleStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp StatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if resp.StorageUsage < 5 {
		t.Fatalf("回退磁盘遍历应统计到 user 桶 5 字节，got %d（resp=%+v）", resp.StorageUsage, resp.StorageUsage)
	}
}
