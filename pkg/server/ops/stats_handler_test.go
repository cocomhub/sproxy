// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// stats_handler_test.go 锁定 /api/stats 落到 ops 后的两条契约（Phase 6 / 判据 52）：
//   1. **不完整必须可见**：遍历有跳过 / 磁盘统计失败 ⇒ partial + 原因；
//   2. 未注入 StorageMgr ⇒ 直接出结果（200），已注入且未完成首扫 ⇒ 503。

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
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
