// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"

	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// testPrincipalKey 是测试用请求主体键（**只在本包测试内使用**）。
//
// 为什么包内自带：本域通过 `Deps.RoleOfRequest` / `Deps.Owner` 取请求主体，
// 生产实现由装配层提供（依赖认证域）。测试只需一个可注入的等价物 ⇒ 不 import 装配根。
type testPrincipalKey struct{}

// testPrincipal 是测试用的请求主体（owner + role）。
type testPrincipal struct {
	Owner string
	Role  string
}

// settingsCtx 构造带测试主体的 ctx（包内等价于装配层的 settingsCtx）。
func settingsCtx(owner, role string) context.Context {
	return context.WithValue(context.Background(), testPrincipalKey{}, testPrincipal{Owner: owner, Role: role})
}

// testRoleOfRequest 是 Deps.RoleOfRequest 的测试实现（从测试 ctx 取角色）。
func testRoleOfRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if p, ok := r.Context().Value(testPrincipalKey{}).(testPrincipal); ok {
		return p.Role
	}
	return ""
}

// testOwner 是 Deps.Owner 的测试实现（从测试 ctx 取归属）。
func testOwner(r *http.Request) string {
	if r == nil {
		return ""
	}
	if p, ok := r.Context().Value(testPrincipalKey{}).(testPrincipal); ok {
		return p.Owner
	}
	return ""
}

// testNormalizeOwner 是 Deps.NormalizeOwner 的测试实现（恒等）。
func testNormalizeOwner(s string) string { return s }

// testAuditRecorder 把 Deps.AuditEvent 适配到 slog（测试用于捕获审计动作名）。
func testAuditRecorder(logger *slog.Logger) func(context.Context, Event) {
	return func(_ context.Context, evt Event) {
		if logger == nil {
			return
		}
		logger.Info(evt.Action,
			"volume", evt.Volume, "object_type", evt.ObjectType,
			"object", evt.Object, "result", evt.Result, "detail", evt.Detail)
	}
}

// doSettingsReq 用给定 ctx/body 调 handler（测试通用发请求助手）。
func doSettingsReq(t *testing.T, h http.Handler, ctx context.Context, method, target string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequestWithContext(ctx, method, target, nil)
	} else {
		r = httptest.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

// withTestVolSet 把卷集注入 Service（并保证日志器可用）后返回它。
func withTestVolSet(w *Service, vs *registry.Set) *Service {
	if w.log == nil {
		w.log = testLogger()
	}
	w.d.VolSet = func() *registry.Set { return vs }
	// 请求主体：测试用 ctx 注入（生产由装配层从认证域取）。
	if w.d.RoleOfRequest == nil {
		w.d.RoleOfRequest = testRoleOfRequest
	}
	if w.d.Owner == nil {
		w.d.Owner = testOwner
	}
	if w.d.NormalizeOwner == nil {
		w.d.NormalizeOwner = testNormalizeOwner
	}
	// 卷 ACL 归属（生产由装配层的 volumeAllowedFor 提供）。
	if w.d.VolumeAllowedFor == nil {
		w.d.VolumeAllowedFor = func(owner, volName string) bool {
			if vs == nil {
				return false
			}
			v, ok := vs.ByName(volName)
			return ok && v.Authorize(owner)
		}
	}
	return w
}

// testLogger 返回丢弃输出的测试日志器。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// cacheWiringTestPool 是测试池名。
const cacheWiringTestPool = "pool1"

// cacheWiringExtra 构造卷 extra 里的 cache 段。
func cacheWiringExtra(persistPrivate bool) map[string]any {
	return map[string]any{"cache": map[string]any{
		"pool":            cacheWiringTestPool,
		"persist_private": persistPrivate,
	}}
}

// newCacheWiringFixture 构造带真实池的 Service（最小可运行装配）。
func newCacheWiringFixture(t *testing.T, mutate func(*config.Config)) *Service {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.Volumes = []config.VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	if mutate != nil {
		mutate(cfg)
	}
	w, err := Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { w.Disable() })
	return w
}

// cacheSettingsRoutes 挂载卷设置路由（测试用：只覆盖 cache 分区）。
func cacheSettingsRoutes(s *Service) http.Handler { return s.CacheSettingsRoutesForTest() }
