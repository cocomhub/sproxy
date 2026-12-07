// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// --- nil 安全（判据 16：接收者本身 + Deps 字段两层）---

// TestService_NilSafe 锁定零值与真 nil 的访问器契约。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	if nils.tenantFor("alice") != nil {
		t.Fatal("nil Service 的 tenantFor 应为 nil")
	}
	if nils.requestOwner(nil) != "" {
		t.Fatal("nil Service 的 requestOwner 应为空串")
	}
	if nils.normalizeOwner("alice") != "alice" {
		t.Fatal("nil Service 的 normalizeOwner 应恒等")
	}
	nils.recordAudit(context.Background(), Event{}) // 不得 panic
	nils.SetTenantResolver(nil)
	nils.SetOwnerResolver(nil, nil)
	nils.SetLogger(nil)
	nils.SetEventSink(nil)

	z := &Service{}
	if z.tenantFor("x") != nil || z.requestOwner(nil) != "" || z.normalizeOwner("x") != "x" {
		t.Fatal("零值 Service 的访问器契约不符")
	}
	if z.loggerOrDefault() == nil {
		t.Fatal("loggerOrDefault 必须非 nil")
	}
}

// TestService_SetAccessorsTakeEffect 行为面验证四个 Set*（判据：只断言字段被赋值会漏「注入成功但使用点读旧字段」）。
func TestService_SetAccessorsTakeEffect(t *testing.T) {
	t.Parallel()
	tnt := &storage.Tenant{}
	s := &Service{}
	s.SetTenantResolver(func(o string) *storage.Tenant {
		if o != "alice" {
			t.Errorf("tenantFor 收到 %q", o)
		}
		return tnt
	})
	s.SetOwnerResolver(func(*http.Request) string { return "bob" }, func(string) string { return "BOB" })
	var got Event
	s.SetEventSink(func(_ context.Context, evt Event) { got = evt })

	if s.tenantFor("alice") != tnt {
		t.Fatal("SetTenantResolver 未生效")
	}
	if s.requestOwner(nil) != "bob" {
		t.Fatal("SetOwnerResolver 的 ownerOf 未生效")
	}
	if s.normalizeOwner("x") != "BOB" {
		t.Fatal("SetOwnerResolver 的 normalize 未生效")
	}
	s.recordAudit(context.Background(), Event{Action: "probe"})
	if got.Action != "probe" {
		t.Fatal("SetEventSink 未生效")
	}
}

// TestReadOwnerDefaultSecret_FailsClosed 锁定「卷集未装配 ⇒ ErrSecretsTenantUnavailable」。
//
// 判据（安全）：默认 secrets 读取必须 fail-closed —— 返回空字节 + nil error 会让调用方
// 用空密钥去解密，症状漂移到很远的地方。
func TestReadOwnerDefaultSecret_FailsClosed(t *testing.T) {
	t.Parallel()
	if _, err := ReadOwnerDefaultSecret(context.Background(), nil, "alice", "s", nil); !errors.Is(err, ErrSecretsTenantUnavailable) {
		t.Fatalf("未装配卷集 err = %v, want ErrSecretsTenantUnavailable", err)
	}
}

// TestErrSecretsTenantUnavailable_IsSentinel 锁定哨兵可被 errors.Is 识别（包装后仍可）。
func TestErrSecretsTenantUnavailable_IsSentinel(t *testing.T) {
	t.Parallel()
	wrapped := errors.Join(ErrSecretsTenantUnavailable, errors.New("ctx"))
	if !errors.Is(wrapped, ErrSecretsTenantUnavailable) {
		t.Fatal("哨兵必须可被 errors.Is 识别")
	}
}

// TestHandleCreateSecret_TenantFirstThenBody 锁定**解析顺序**：先解析租户（未装配 ⇒ 503），
// 再解请求体。
//
// 判据（写断言时先读实现）：我最初断言「空 body ⇒ 400」，实测是 503 —— 因为
// handler 把「租户不可用」当成**前置条件**（拿不到 Manager 就无从解析 body）。
// 顺序本身是对的：租户不可用是部署问题，应先于用户输入错误暴露。
func TestHandleCreateSecret_TenantFirstThenBody(t *testing.T) {
	t.Parallel()
	s := &Service{}
	rec := httptest.NewRecorder()
	s.HandleCreateSecret(rec, httptest.NewRequest(http.MethodPost, "/api/secrets", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未装配租户 = %d, want 503（租户解析先于 body 解析）", rec.Code)
	}
}

// TestHandleListSecrets_TenantUnavailable503 锁定租户不可用 ⇒ 503（不是 500）。
//
// 判据：租户不可用是**部署/配置**问题，503 表达「稍后重试/去修配置」；
// 500 会让人以为是代码故障。
func TestHandleListSecrets_TenantUnavailable503(t *testing.T) {
	t.Parallel()
	s := &Service{} // tenantFor 恒 nil
	rec := httptest.NewRecorder()
	s.HandleListSecrets(rec, httptest.NewRequest(http.MethodGet, "/api/secrets", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("租户不可用 = %d, want 503", rec.Code)
	}
}

// TestAllHandlers_TenantUnavailable503 锁定四个 handler 在租户不可用时**一致**返回 503。
//
// 判据：四个端点共用同一 owner 贯穿与错误分类（`secretManagerOrFail`），
// 任一漏改会导致同一部署问题在不同端点表现为 503 / 500 / 404 —— 最难排查的一类不一致。
func TestAllHandlers_TenantUnavailable503(t *testing.T) {
	t.Parallel()
	s := &Service{}
	cases := []struct {
		name string
		fn   http.HandlerFunc
		req  *http.Request
	}{
		{"create", s.HandleCreateSecret, httptest.NewRequest(http.MethodPost, "/api/secrets", nil)},
		{"list", s.HandleListSecrets, httptest.NewRequest(http.MethodGet, "/api/secrets", nil)},
		{"export", s.HandleExportSecret, withPathValue(http.MethodGet, "/api/secrets/x", "x")},
		{"delete", s.HandleDeleteSecret, withPathValue(http.MethodDelete, "/api/secrets/x", "x")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c.fn(rec, c.req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s: code = %d, want 503 (body=%s)", c.name, rec.Code, rec.Body.String())
			}
		})
	}
}

// withPathValue 构造带 path 参数的请求（{name} 通配）。
func withPathValue(method, target, name string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.SetPathValue("name", name)
	return r
}

// TestSecretsManagerFromTenant_NilTenant 锁定 nil/无根租户 ⇒ 哨兵错误（不 panic）。
func TestSecretsManagerFromTenant_NilTenant(t *testing.T) {
	t.Parallel()
	for _, tnt := range []*storage.Tenant{nil, {}} {
		if _, err := secretsManagerFromTenant(tnt, nil); !errors.Is(err, ErrSecretsTenantUnavailable) {
			t.Fatalf("租户 %v err = %v, want ErrSecretsTenantUnavailable", tnt, err)
		}
	}
}

// TestSecretManagerOrFail_NilService 锁定 nil Service 上的 handler 调用不 panic。
func TestSecretManagerOrFail_NilService(t *testing.T) {
	t.Parallel()
	var nils *Service
	rec := httptest.NewRecorder()
	nils.HandleListSecrets(rec, httptest.NewRequest(http.MethodGet, "/api/secrets", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil Service = %d, want 503", rec.Code)
	}
}
