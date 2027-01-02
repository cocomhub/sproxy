// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestHandleStats_AnonymousScopedUnlessAdminRole 锁定未认证（actor 空且非 admin principal）
// 的 /api/stats 只能看到 anonymous 租户统计（旧实现把空 actor 当 admin ⇒ 遍历全局根泄露
// 其它 owner 的文件数/大小）；显式 admin principal 仍可按全局口径。
func TestHandleStats_AnonymousScopedUnlessAdminRole(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, f := range []struct {
		rel  string
		size int
	}{
		{"alice/user/secret.bin", 10},
		{"anonymous/user/a.txt", 5},
	} {
		p := filepath.Join(root, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(p, make([]byte, f.size), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	cfg := config.Default()
	cfg.StorageRoot = root
	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
	})
	call := func(r *http.Request) StatsResponse {
		rec := httptest.NewRecorder()
		svc.HandleStats(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp StatsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp
	}
	reqAnon := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	reqAnon = reqAnon.WithContext(authn.WithPrincipal(reqAnon.Context(), &authn.Principal{Role: "user"}))
	anon := call(reqAnon)
	if anon.DiskUsage.TotalFiles != 1 || anon.DiskUsage.TotalSize != 5 {
		t.Fatalf("匿名 stats 只能见 anonymous 租户（1 文件/5B），got files=%d size=%d",
			anon.DiskUsage.TotalFiles, anon.DiskUsage.TotalSize)
	}
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	reqAdmin = reqAdmin.WithContext(authn.WithPrincipal(reqAdmin.Context(), &authn.Principal{Role: "admin"}))
	adminResp := call(reqAdmin)
	if adminResp.DiskUsage.TotalFiles != 2 || adminResp.DiskUsage.TotalSize != 15 {
		t.Fatalf("admin role 应见全局聚合（2 文件/15B），got files=%d size=%d",
			adminResp.DiskUsage.TotalFiles, adminResp.DiskUsage.TotalSize)
	}
}

// TestHandleStats_AdminRoleWithActorStillGlobal 锁定管理员身份判定优先于 actor：
// 经 SproxySig 认证的 admin（Principal.Role=admin 且 actor=AK 名非空）仍必须返回全局聚合，
// 不能因 actor 非空被当成普通租户（文档：admin 角色返回全局聚合）。
func TestHandleStats_AdminRoleWithActorStillGlobal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, f := range []struct {
		rel  string
		size int
	}{
		{"alice/user/secret.bin", 10},
		{"anonymous/user/a.txt", 5},
	} {
		p := filepath.Join(root, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(p, make([]byte, f.size), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	cfg := config.Default()
	cfg.StorageRoot = root
	svc := NewStatsView(StatsDeps{
		Config:            func() *config.Config { return cfg },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
	})
	req := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	ctx := authn.WithActor(req.Context(), "admin-ak")
	ctx = authn.WithPrincipal(ctx, &authn.Principal{Role: "admin"})
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	svc.HandleStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp StatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.DiskUsage.TotalFiles != 2 || resp.DiskUsage.TotalSize != 15 {
		t.Fatalf("admin+actor 应见全局聚合（2 文件/15B），got files=%d size=%d",
			resp.DiskUsage.TotalFiles, resp.DiskUsage.TotalSize)
	}
}
