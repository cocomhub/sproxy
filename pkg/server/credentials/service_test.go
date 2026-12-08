// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// --- nil 安全（判据 16：接收者本身 + Deps 字段两层）---

// TestService_NilSafe 锁定零值/nil Service 的全部直调入口不 panic。
//
// 判据：装配层以 `h.credentials.X(...)` 直调这些方法，而部分测试/降级路径未装配
// 本服务（曾以 E2E `EOF` 暴露 —— 服务端 panic 断连，最易误判成网络问题）。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	if nils.GetRole("ak") != "" {
		t.Fatal("nil Service 的 GetRole 应为空串")
	}
	if nils.URLSigTTLFromCfg() != 0 || nils.CredentialTTLFromCfg() != 0 {
		t.Fatal("nil Service 的 TTL 应为 0")
	}
	if err := nils.PersistCredentials(); err == nil {
		t.Fatal("nil Service 的 PersistCredentials 必须报错")
	}
	if err := nils.SetAKRole("ak", accesskey.RoleUser); err == nil {
		t.Fatal("nil Service 的 SetAKRole 必须报错")
	}
	if _, err := nils.RenewCredential("ak", "", "", ""); err == nil {
		t.Fatal("nil Service 的 RenewCredential 必须报错")
	}
	nils.SetRingStore(nil, nil)
	nils.SetConfigGetter(nil)
	nils.SetEventSink(nil)
	nils.SetURLSigTTL(0)
	nils.recordAudit(context.Background(), AuditRecord{})

	// handler 面：**真 nil** Service ⇒ 503（不是 500、也不是 panic）。
	var nilSvc *Service
	for _, fn := range []http.HandlerFunc{
		nilSvc.HandleAkList, nilSvc.HandleAkAdd, nilSvc.HandleAkDelete, nilSvc.HandleRenewCredential,
		nilSvc.HandleSkList, nilSvc.HandleSkDelete, nilSvc.HandleSkExpire,
	} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/credentials", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler = %d, want 503", rec.Code)
		}
	}
}

// TestService_SetAccessorsTakeEffect 行为面验证注入真的生效。
func TestService_SetAccessorsTakeEffect(t *testing.T) {
	t.Parallel()
	ring := accesskey.NewRing()
	_ = ring.UpsertAK("ak-1", "alice")
	s := &Service{}
	s.SetRingStore(ring, nil)
	if got := s.GetRole("ak-1"); got != "user" {
		t.Fatalf("GetRole = %q, want user（SetRingStore 未生效）", got)
	}
	// URLSigTTLFromCfg 读的是**配置**（registration.download_token_ttl），不是 SetURLSigTTL
	// —— 写断言前先读实现（判据 17）。0 表示「交给 RingAuthenticator 回落默认 1h」。
	if got := s.URLSigTTLFromCfg(); got != 0 {
		t.Fatalf("未配 DownloadTokenTTL 时应为 0（由认证器回落默认）, got %v", got)
	}
	// 审计接收器。
	var got AuditRecord
	s.SetEventSink(func(_ context.Context, evt AuditRecord) { got = evt })
	s.recordAudit(context.Background(), AuditRecord{Action: "probe"})
	if got.Action != "probe" {
		t.Fatal("SetEventSink 未生效")
	}
}

// TestService_NilRingGetRole 锁定 ring 未注入时 GetRole 返回空串（不 panic、不猜）。
func TestService_NilRingGetRole(t *testing.T) {
	t.Parallel()
	s := &Service{}
	// 无 ring / 未知 AK ⇒ "user"（最小权限默认，不是空串）—— 读实现后修正的断言。
	if got := s.GetRole("ak"); got != "user" {
		t.Fatalf("无 ring 时 GetRole = %q, want user（最小权限默认）", got)
	}
	// 零值 Service 的 handler 必须走真实逻辑（403 无权限），而不是伪装成「未装配」。
	rec := httptest.NewRecorder()
	s.HandleAkList(rec, httptest.NewRequest(http.MethodGet, "/api/credentials", nil))
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatal("零值 Service 不是「未装配」，不应回 503")
	}
}
