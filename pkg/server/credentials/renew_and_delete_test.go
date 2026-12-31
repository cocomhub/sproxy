// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

// renew_and_delete_test.go 覆盖两条高敏凭据运维流程（此前 `HandleRenewCredential` 9.4%、
// `RenewCredential` 5.0%、`HandleAkDelete` 8.1%）：
//
//   - **SK renew**：仅本人 AK 可续（非本人按 404 不泄存在性）；新 SK 有效期由服务端配置
//     决定；信封必须能用**本次命中条目 SK** 解开；持久化失败 → 500 + `credential_persist_error`
//     审计且**不外泄存储路径**；
//   - **AK 删除**：admin 专属；**confirm 必须等于目标 AK**；**admin 角色 AK 不可删除**
//     （防唯一 admin 自删 → 下一个注册者接管的竞态）；有活跃 SK 且非 force → 400；
//     不存在 → 404；持久化失败 → 500 + 审计。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
)

// renewRing 构造「alice 为 admin、bob 为 user」且条目**存活**的 Ring。
//
// 注意 `adminRing`（ak_add_gate_test.go）用 ttl=0 注册 ⇒ `ExpiresAt == now` ⇒ 条目
// **立刻过期**（`aliveLocked` 要求 now < ExpiresAt）；renew 与「活跃 SK 闸门」都要求存活
// 条目，故本文件自带 ttl=1h 的夹具。
func renewRing(t *testing.T) *accesskey.Ring {
	t.Helper()
	ring := accesskey.NewRing()
	if _, _, err := ring.AddRegistration("AK-ALICE-ADMIN", "alice", skBytes(0x01), nil, accesskey.RoleAdmin, time.Hour); err != nil {
		t.Fatalf("AddRegistration(alice): %v", err)
	}
	if _, _, err := ring.AddRegistration("AK-BOB-USER", "bob", skBytes(0x02), nil, accesskey.RoleUser, time.Hour); err != nil {
		t.Fatalf("AddRegistration(bob): %v", err)
	}
	return ring
}

// failingCredStore 让持久化失败（带一个像真实路径的错误文案，用于断言不泄漏）。
type failingCredStore struct{}

func (failingCredStore) Load() ([]accesskey.Key, error) { return nil, nil }
func (failingCredStore) Save([]accesskey.Key) error {
	return errors.New("写 /var/lib/sproxy/secret/credentials.json 失败")
}

// renewReq 构造 POST /api/credentials/{ak}/renew 请求。
func renewReq(actor, targetAK, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/credentials/"+targetAK+"/renew", strings.NewReader(body))
	r.SetPathValue("ak", targetAK)
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// deleteReq 构造 DELETE /api/credentials/{ak} 请求。
func deleteReq(actor, targetAK, body string) *http.Request {
	r := httptest.NewRequest(http.MethodDelete, "/api/credentials/"+targetAK, strings.NewReader(body))
	r.SetPathValue("ak", targetAK)
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// TestHandleRenewCredential_States：续租的状态机与「信封可解」端到端。
func TestHandleRenewCredential_States(t *testing.T) {
	t.Parallel()
	const aliceAK = "AK-ALICE-ADMIN"

	// nil 服务 ⇒ 503。
	rec := httptest.NewRecorder()
	var nilSvc *Service
	nilSvc.HandleRenewCredential(rec, renewReq(aliceAK, aliceAK, "{}"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil 服务应 503，got %d", rec.Code)
	}

	// 非本人 / 未认证 ⇒ 404（不泄目标 AK 存在性）。
	for _, actor := range []string{"AK-BOB-USER", ""} {
		svc := NewForTest(renewRing(t))
		rec = httptest.NewRecorder()
		svc.HandleRenewCredential(rec, renewReq(actor, aliceAK, "{}"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("actor=%q 续租他 AK 应 404，got %d", actor, rec.Code)
		}
	}

	// 非法 JSON ⇒ 400。
	svc := NewForTest(renewRing(t))
	rec = httptest.NewRecorder()
	svc.HandleRenewCredential(rec, renewReq(aliceAK, aliceAK, "{bad"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400，got %d", rec.Code)
	}

	// 不存在的 AK（actor==target）⇒ 404。
	svcGhost := NewForTest(renewRing(t))
	rec = httptest.NewRecorder()
	svcGhost.HandleRenewCredential(rec, renewReq("AK-GHOST", "AK-GHOST", "{}"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知 AK 续租应 404，got %d", rec.Code)
	}

	// 成功：200 + 信封可用命中的 SK 解开 + 新条目落 Ring + 审计。
	ring := renewRing(t)
	svc = NewForTest(ring)
	sink := &credAuditSink{}
	sink.attach(svc)
	rec = httptest.NewRecorder()
	svc.HandleRenewCredential(rec, renewReq(aliceAK, aliceAK, "{}"))
	if rec.Code != http.StatusOK {
		t.Fatalf("续租应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	var resp RenewCredentialResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if resp.AK != aliceAK || resp.SKID == "" || resp.Kind != accesskey.KindSecretWrap {
		t.Fatalf("回包字段不符：%+v", resp)
	}
	if resp.WrapKeyAK != aliceAK {
		t.Fatalf("WrapKeyAK 应为请求 AK，got %q", resp.WrapKeyAK)
	}
	if !resp.ExpiresAt.After(time.Now()) {
		t.Fatalf("ExpiresAt 应在未来，got %v", resp.ExpiresAt)
	}
	// **信封必须能用本次命中的旧 SK 解开**，得到的新 SK 与 Ring 中登记的一致。
	mesh := accesskey.ParseMesh(aliceAK)
	wrapKey, err := credentialWrapKey(skBytes(0x01), aliceAK, mesh)
	if err != nil {
		t.Fatalf("派生信封密钥: %v", err)
	}
	newSK, derr := accesskey.DecryptSecret(resp.WrappedSecret, wrapKey)
	if derr != nil {
		t.Fatalf("信封应能用命中的旧 SK 解开: %v", derr)
	}
	entry, alive, gerr := ring.GetEntry(aliceAK, resp.SKID)
	if gerr != nil || !alive {
		t.Fatalf("新 SK 条目应存在且活跃: alive=%v err=%v", alive, gerr)
	}
	if string(entry.SK) != string(newSK) {
		t.Fatal("解出的新 SK 必须与 Ring 登记的条目一致")
	}
	if len(sink.events) != 1 || sink.events[0].Action != AuditActionCredRenew || sink.events[0].Result != auditResultSuccess {
		t.Fatalf("续租应留成功审计，got %+v", sink.events)
	}

	// 持久化失败 ⇒ 500 + credential_persist_error 审计，且 Detail 不含存储路径。
	svcFail := NewForTest(renewRing(t))
	svcFail.store = failingCredStore{}
	sinkFail := &credAuditSink{}
	sinkFail.attach(svcFail)
	rec = httptest.NewRecorder()
	svcFail.HandleRenewCredential(rec, renewReq(aliceAK, aliceAK, "{}"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("持久化失败应 500，got %d（%s）", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "/var/lib") {
		t.Fatalf("响应不得泄漏存储路径：%s", rec.Body.String())
	}
	if len(sinkFail.events) != 1 || sinkFail.events[0].Action != AuditActionCredPersistFail {
		t.Fatalf("持久化失败应留 credential_persist_error 审计，got %+v", sinkFail.events)
	}
	if strings.Contains(sinkFail.events[0].Detail, "/var/lib") {
		t.Fatalf("审计 Detail 不得含存储路径：%q", sinkFail.events[0].Detail)
	}
}

// TestRenewCredential_RingUnavailable：未装配 Ring 的两态都返回哨兵。
func TestRenewCredential_RingUnavailable(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if _, err := nilSvc.RenewCredential("ak", "", "", ""); !errors.Is(err, ErrCredentialRingUnavailable) {
		t.Fatalf("nil 应 ErrCredentialRingUnavailable，got %v", err)
	}
	if _, err := (&Service{}).RenewCredential("ak", "", "", ""); !errors.Is(err, ErrCredentialRingUnavailable) {
		t.Fatalf("ring==nil 应 ErrCredentialRingUnavailable，got %v", err)
	}
}

// TestHandleAkDelete_States：admin 专属 / confirm 门槛 / admin AK 不可删 / force 语义 / 404 / 持久化失败。
func TestHandleAkDelete_States(t *testing.T) {
	t.Parallel()
	const adminAK = "AK-ALICE-ADMIN"
	const bobAK = "AK-BOB-USER"

	// nil 服务 ⇒ 503。
	rec := httptest.NewRecorder()
	var nilSvc *Service
	nilSvc.HandleAkDelete(rec, deleteReq(adminAK, bobAK, `{"confirm":"`+bobAK+`"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil 服务应 503，got %d", rec.Code)
	}

	// 非 admin / 未认证 ⇒ 403。
	for _, actor := range []string{bobAK, "", "ghost"} {
		svc := NewForTest(renewRing(t))
		rec = httptest.NewRecorder()
		svc.HandleAkDelete(rec, deleteReq(actor, bobAK, `{"confirm":"`+bobAK+`"}`))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("actor=%q 应 403，got %d", actor, rec.Code)
		}
	}

	// 严格 body（未知字段 ⇒ 400）。
	svc := NewForTest(renewRing(t))
	rec = httptest.NewRecorder()
	svc.HandleAkDelete(rec, deleteReq(adminAK, bobAK, `{"confirm":"`+bobAK+`","typo":1}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知字段应 400，got %d", rec.Code)
	}

	// confirm 不匹配 ⇒ 400。
	rec = httptest.NewRecorder()
	svc.HandleAkDelete(rec, deleteReq(adminAK, bobAK, `{"confirm":"WRONG"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("confirm 不匹配应 400，got %d", rec.Code)
	}

	// **admin 角色 AK 不可删除**（防唯一 admin 自删 → 下个注册者接管）。
	ringAdmin := renewRing(t)
	svcAdmin := NewForTest(ringAdmin)
	sink := &credAuditSink{}
	sink.attach(svcAdmin)
	rec = httptest.NewRecorder()
	svcAdmin.HandleAkDelete(rec, deleteReq(adminAK, adminAK, `{"confirm":"`+adminAK+`"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("删除 admin 角色 AK 应 400，got %d", rec.Code)
	}
	if _, ok := ringAdmin.GetKey(adminAK); !ok {
		t.Fatal("被拒后 admin AK 必须仍在 Ring")
	}
	if len(sink.events) != 1 || sink.events[0].Result != auditResultDenied {
		t.Fatalf("admin AK 删除拒绝应留 denied 审计，got %+v", sink.events)
	}

	// 有活跃 SK 且非 force ⇒ 400。
	rec = httptest.NewRecorder()
	svc.HandleAkDelete(rec, deleteReq(adminAK, bobAK, `{"confirm":"`+bobAK+`"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("有活跃 SK 且非 force 应 400，got %d", rec.Code)
	}
	if _, ok := ringAdmin.GetKey(bobAK); !ok {
		t.Fatal("被拒后 bob AK 必须仍在")
	}

	// 不存在 AK ⇒ 404（confirm 匹配目标）。
	rec = httptest.NewRecorder()
	svc.HandleAkDelete(rec, deleteReq(adminAK, "AK-GHOST", `{"confirm":"AK-GHOST","force":true}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在 AK 应 404，got %d", rec.Code)
	}

	// 持久化失败 ⇒ 500 + credential_persist_error 审计（AK 已从内存删，不丢内存态）。
	ringFail := renewRing(t)
	svcFail := NewForTest(ringFail)
	svcFail.store = failingCredStore{}
	sinkFail := &credAuditSink{}
	sinkFail.attach(svcFail)
	rec = httptest.NewRecorder()
	svcFail.HandleAkDelete(rec, deleteReq(adminAK, bobAK, `{"confirm":"`+bobAK+`","force":true}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("持久化失败应 500，got %d", rec.Code)
	}
	if len(sinkFail.events) != 1 || sinkFail.events[0].Action != AuditActionCredPersistFail {
		t.Fatalf("应留 credential_persist_error 审计，got %+v", sinkFail.events)
	}

	// force=true ⇒ 200 且 AK 从 Ring 消失 + 成功审计。
	rec = httptest.NewRecorder()
	svcAdmin.HandleAkDelete(rec, deleteReq(adminAK, bobAK, `{"confirm":"`+bobAK+`","force":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("force 删除应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if _, ok := ringAdmin.GetKey(bobAK); ok {
		t.Fatal("删除后 AK 应从 Ring 消失（其 SK 立即失效）")
	}
	last := sink.events[len(sink.events)-1]
	if last.Action != AuditActionCredAKDelete || last.Result != auditResultSuccess {
		t.Fatalf("删除应留成功审计，got %+v", last)
	}
	_ = context.Background
}
