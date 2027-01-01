// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package verify

// handler_success_test.go 补 `HandleVerify` 的成功路径与联动出口（此前 `audit`/`alert`/`Routes`
// 0%，`HandleVerify` 42.9%——只测了严格请求体的 400 分支）：
//
//   - 全一致 ⇒ 200 + 归一化 `Report`（空集合是 `[]`）+ **success 审计**（detail 含计数）+ **不告警**；
//   - 不一致/缺失 ⇒ 审计 result=error + **告警联动**（owner 归一化后传出；count=mismatched+missing）；
//   - `audit`/`alert` 的 nil 安全（nil 服务 / Deps 未注入）；
//   - `Routes()` 的路由形状与两端分类（R38 数据化路由）；`RoutePrefix` 字面量。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/router"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// verifyRecorders 收集审计与告警调用。
type verifyRecorders struct {
	audits []string
	alerts []string
}

func (r *verifyRecorders) attach(d *Deps) {
	d.Audit = func(_ context.Context, action, objectType, object, result, detail string) {
		r.audits = append(r.audits, action+"|"+objectType+"|"+object+"|"+result+"|"+detail)
	}
	d.Alert = func(_ context.Context, owner string, count int, detail string) {
		r.alerts = append(r.alerts, owner+"|"+itoa(count)+"|"+detail)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// runVerify 发一次 POST /api/verify（actor 为空表示未认证=anonymous）。
func runVerify(s *Service, body, actor string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/verify", strings.NewReader(body))
	if actor != "" {
		req = req.WithContext(authn.WithActor(req.Context(), actor))
	}
	rec := httptest.NewRecorder()
	s.HandleVerify(rec, req)
	return rec
}

// TestHandleVerify_SuccessAuditAndNoAlert：全部一致 ⇒ 200 + Report + success 审计 + 不触发告警。
func TestHandleVerify_SuccessAuditAndNoAlert(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t, "alice", map[string]string{"a.txt": "hello"})
	d := f.deps()
	recs := &verifyRecorders{}
	recs.attach(&d)
	s := New(d)

	rec := runVerify(s, `{"volume":"vol-a"}`, "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rep Report
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("解析 Report: %v (%s)", err, rec.Body.String())
	}
	if rep.Total != 1 || rep.Ok != 1 || len(rep.Mismatched) != 0 || len(rep.Missing) != 0 || len(rep.Errors) != 0 {
		t.Fatalf("全一致报告不符: %+v", rep)
	}
	// 空集合必须是 [] 而不是 null（Normalize 契约）。
	if !strings.Contains(rec.Body.String(), `"mismatched":[]`) {
		t.Fatalf("空集合应序列化为 []: %s", rec.Body.String())
	}
	// 审计：action=verify / objectType=volume / object=卷名 / success；detail 汇总计数。
	if len(recs.audits) != 1 {
		t.Fatalf("应恰好一条审计，got %v", recs.audits)
	}
	wantDetail := "volume=vol-a ok=1 mismatched=0 missing=0 errors=0 skipped=0"
	if recs.audits[0] != "verify|volume|vol-a|success|"+wantDetail {
		t.Fatalf("审计记录不符: %q", recs.audits[0])
	}
	if len(recs.alerts) != 0 {
		t.Fatalf("全一致不得告警，got %v", recs.alerts)
	}
}

// TestHandleVerify_MismatchAuditsErrorAndAlerts：不一致 ⇒ 审计 error + 告警联动（owner 归一化）。
func TestHandleVerify_MismatchAuditsErrorAndAlerts(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t, "alice", map[string]string{"a.txt": "hello"})
	// 篡改磁盘内容（台账仍是 hello 的 sha）⇒ mismatch（并被隔离）。
	f.write(t, "a.txt", "tampered")
	d := f.deps()
	recs := &verifyRecorders{}
	recs.attach(&d)
	s := New(d)

	rec := runVerify(s, `{"volume":"vol-a"}`, "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rep Report
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("解析 Report: %v", err)
	}
	if len(rep.Mismatched) == 0 {
		t.Fatalf("篡改后应报 mismatch: %+v", rep)
	}
	if len(recs.audits) != 1 || !strings.Contains(recs.audits[0], "|error|") {
		t.Fatalf("不一致应记 error 审计，got %v", recs.audits)
	}
	if len(recs.alerts) != 1 {
		t.Fatalf("不一致应触发告警一次，got %v", recs.alerts)
	}
	// 告警 owner 经 NormalizeOwner（alice）、count = mismatched+missing、detail 与审计同源。
	prefix := "alice|"
	if !strings.HasPrefix(recs.alerts[0], prefix) {
		t.Fatalf("告警 owner 应为 alice: %q", recs.alerts[0])
	}
	if !strings.Contains(recs.alerts[0], "volume=vol-a") {
		t.Fatalf("告警 detail 应含汇总: %q", recs.alerts[0])
	}

	// 未认证（anonymous）⇒ 告警 owner 归一化为 anonymous。
	f2 := newTenantFixture(t, "alice", map[string]string{"b.txt": "hello"})
	f2.write(t, "b.txt", "tampered")
	d2 := f2.deps()
	recs2 := &verifyRecorders{}
	recs2.attach(&d2)
	s2 := New(d2)
	rec2 := runVerify(s2, `{}`, "")
	if rec2.Code != http.StatusOK {
		t.Fatalf("anonymous status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if len(recs2.alerts) != 1 || !strings.HasPrefix(recs2.alerts[0], storage.NormalizeOwner("")+"|") {
		t.Fatalf("未认证告警 owner 应为 %q，got %v", storage.NormalizeOwner(""), recs2.alerts)
	}
}

// TestVerify_AuditAlertNilSafe：nil 服务与未注入 Deps 的 audit/alert 出口不得 panic。
func TestVerify_AuditAlertNilSafe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var nilSvc *Service
	nilSvc.audit(ctx, "verify", "volume", "v", "success", "d")
	nilSvc.alert(ctx, "alice", 1, "d")
	(&Service{}).audit(ctx, "verify", "volume", "v", "success", "d")
	(&Service{}).alert(ctx, "alice", 1, "d")
}

// TestVerify_RoutesAndPrefix：Routes 形状 + 两端分类 + 前缀字面量（R38）。
func TestVerify_RoutesAndPrefix(t *testing.T) {
	t.Parallel()
	if RoutePrefix != "/api" {
		t.Fatalf("RoutePrefix = %q，want /api", RoutePrefix)
	}
	s := New(Deps{Busy: new(atomic.Bool), ListTenantIDs: func() []string { return nil }})
	routes := s.Routes()
	if len(routes) != 1 {
		t.Fatalf("应仅注册 1 条路由，got %d", len(routes))
	}
	r := routes[0]
	if r.Method != http.MethodPost || r.Path != "/verify" {
		t.Fatalf("路由形状不符: %s %s", r.Method, r.Path)
	}
	if r.Server != router.ClassAuth || r.Local != router.ClassTunnel {
		t.Fatalf("两端分类不符: server=%v local=%v", r.Server, r.Local)
	}
	if !r.Mutating {
		t.Fatal("POST /api/verify 是变更型（隔离/清理）⇒ Mutating 必须 true")
	}
	if r.H == nil {
		t.Fatal("路由 H 不得为 nil")
	}
	// 路由 H 必须就是 HandleVerify（可调用且走完整状态机）。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/verify", strings.NewReader("{}"))
	r.H(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("经路由 H 调用应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleVerify_NilListTenantIDs：`Deps.ListTenantIDs` 未注入（nil）时不得 panic
// （与同包其它 nil 安全访问器一致：按「无租户列表」处理 ⇒ 回落 anonymous）。
func TestHandleVerify_NilListTenantIDs(t *testing.T) {
	t.Parallel()
	s := New(Deps{Busy: new(atomic.Bool)})
	rec := runVerify(s, `{}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("ListTenantIDs 为 nil 时应 200（不得 panic），got %d（%s）", rec.Code, rec.Body.String())
	}
	var rep Report
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("解析 Report: %v", err)
	}
	if rep.Total != 0 || rep.Ok != 0 {
		t.Fatalf("无租户时报告应为空: %+v", rep)
	}
}
