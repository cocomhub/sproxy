// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

// ak_add_handler_test.go 覆盖 `HandleAkAdd` 的**执行体**（此前 9.1%：闸门用例只覆盖到
// `ReadAKAddRequest`，真正落库/授权/响应的部分没验）。
//
// 这是**提权面**，三条契约尤其不能松：
//  1. `role:"admin"` **必须 400** —— admin 只经首条注册原子授予，管理端点不可创建（防二跳提权）；
//  2. 显式传 secret 时回包 **不得回显** secret；未传才一次性返回生成值（只此一次）；
//  3. 非 admin 的 `role` 必须真的落到 Ring（`node`），否则「声明 node 实际 user」静默降权/提权。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// credAuditSink 捕获审计记录。
type credAuditSink struct{ events []AuditRecord }

func (a *credAuditSink) attach(s *Service) {
	s.SetEventSink(func(_ context.Context, evt AuditRecord) { a.events = append(a.events, evt) })
}

// postAkAdd 以 alice（admin）身份调用 HandleAkAdd。
func postAkAdd(s *Service, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.HandleAkAdd(rec, akAddReq("AK-ALICE-ADMIN", body))
	return rec
}

// TestHandleAkAdd_GeneratesSecretOnceAndAudits：未传 secret ⇒ 200 回显生成值 + 审计。
func TestHandleAkAdd_GeneratesSecretOnceAndAudits(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	sink := &credAuditSink{}
	sink.attach(svc)

	rec := postAkAdd(svc, `{"ak":"AK-NEW-1","owner":"alice"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("新建 AK 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	secret, _ := out["secret"].(string)
	if len(secret) != 64 {
		t.Fatalf("未传 secret 时应一次性返回 64-hex 生成值，got %q", secret)
	}
	if out["ak"] != "AK-NEW-1" {
		t.Fatalf("回包 ak = %v", out["ak"])
	}
	// 生成值必须是 64 位小写 hex（与 import 同形态；大写/非 hex 会让客户端派生失败）。
	if strings.ToLower(secret) != secret {
		t.Fatalf("生成的 secret 应全小写 hex，got %q", secret)
	}
	// 新建的 AK 必须真的进 Ring（否则回包的 secret 无处可用）。
	if _, ok := svc.ring.GetKey("AK-NEW-1"); !ok {
		t.Fatal("新建的 AK 必须已进 Ring")
	}
	if len(sink.events) != 1 || sink.events[0].Action != AuditActionCredAKAdd || sink.events[0].Result != auditResultSuccess {
		t.Fatalf("新建 AK 必须留审计（%s/success），got %+v", AuditActionCredAKAdd, sink.events)
	}
}

// TestHandleAkAdd_ExplicitSecretNotEchoed：显式传 secret ⇒ 200 且回包**不含** secret。
func TestHandleAkAdd_ExplicitSecretNotEchoed(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	const sk = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	rec := postAkAdd(svc, `{"ak":"AK-NEW-2","owner":"alice","secret":"`+sk+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("显式 secret 建 AK 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), sk) {
		t.Fatalf("显式传入的 secret 不得回显：%s", rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if _, has := out["secret"]; has {
		t.Fatalf("显式 secret 时不应有 secret 字段，got %v", out)
	}
}

// TestHandleAkAdd_RoleAdminRejected（安全红线）：role=admin 必须 400 且不建 AK。
func TestHandleAkAdd_RoleAdminRejected(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	rec := postAkAdd(svc, `{"ak":"AK-ESCALATE","owner":"alice","role":"admin"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("role=admin 必须 400（管理端点不可创建 admin），got %d（%s）", rec.Code, rec.Body.String())
	}
	if _, ok := svc.ring.GetKey("AK-ESCALATE"); ok {
		t.Fatal("被拒的 admin 提权请求不得留下 AK")
	}
}

// TestHandleAkAdd_RoleNodePersisted：role=node ⇒ 200 且角色真的落 Ring。
func TestHandleAkAdd_RoleNodePersisted(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	rec := postAkAdd(svc, `{"ak":"AK-NODE-1","owner":"alice","role":"node"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("role=node 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	k, ok := svc.ring.GetKey("AK-NODE-1")
	if !ok {
		t.Fatal("AK 应已入 Ring")
	}
	if k.Role != accesskey.RoleNode {
		t.Fatalf("role=node 必须落到 Ring（否则声明与实权不一致），got %q", k.Role)
	}
	// 落的角色必须真的影响鉴权判定。
	if got := svc.GetRole("AK-NODE-1"); got != string(accesskey.RoleNode) {
		t.Fatalf("GetRole = %q，want node", got)
	}
}

// TestHandleAkAdd_InvalidSecretRejected：secret 非 64-hex ⇒ 400 且不建 AK。
func TestHandleAkAdd_InvalidSecretRejected(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, secret string }{
		{"太短", "abcd"},
		{"非 hex", strings.Repeat("zz", 32)},
		{"奇数长度", strings.Repeat("a", 63)},
	} {
		svc := NewForTest(adminRing(t))
		rec := postAkAdd(svc, `{"ak":"AK-BADSECRET","owner":"alice","secret":"`+c.secret+`"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s：应 400，got %d", c.name, rec.Code)
		}
		if _, ok := svc.ring.GetKey("AK-BADSECRET"); ok {
			t.Fatalf("%s：拒绝后不得留下 AK", c.name)
		}
	}
}

// TestHandleAkAdd_NonAdminForbidden：非 admin / 未认证 ⇒ 403 且无副作用。
func TestHandleAkAdd_NonAdminForbidden(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	for _, actor := range []string{"", "bob", "ghost"} {
		rec := httptest.NewRecorder()
		svc.HandleAkAdd(rec, akAddReq(actor, `{"ak":"AK-HACK","owner":"alice"}`))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("actor=%q 应 403，got %d", actor, rec.Code)
		}
		if _, ok := svc.ring.GetKey("AK-HACK"); ok {
			t.Fatalf("actor=%q 被拒后不得留下 AK", actor)
		}
	}
}

// TestCredentialTTLFromCfg：默认 30d；配置值覆盖；nil Service ⇒ 0。
func TestCredentialTTLFromCfg(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if got := nilSvc.CredentialTTLFromCfg(); got != 0 {
		t.Fatalf("nil Service TTL 应为 0，got %v", got)
	}
	svc := NewForTest(adminRing(t))
	if got := svc.CredentialTTLFromCfg(); got != 30*24*time.Hour {
		t.Fatalf("未配置时应默认 30d，got %v", got)
	}
}
