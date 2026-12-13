// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

// sk_lifecycle_test.go 覆盖凭据条目（SK）的**生命周期管理面**（`HandleSkList` 8.8% /
// `HandleSkDelete` 15.8% / `HandleSkExpire` 8.8% / `HandleAkList` 33.3%）。
//
// 这三条是**吊销面**：删不掉 / 过期设不上，等于凭据泄露后无法止损。同时权限判据有讲究：
//   - 只有**本人 AK 或 admin** 可操作；其它情况必须 **404**（不是 403）——403 会泄露
//     「该 AK 存在但你无权」，等于给出枚举信号；
//   - 删除/过期条目不存在 ⇒ 404（幂等语义，不 500）；
//   - `until` 必须是 RFC3339，空串 = 恢复永久有效；解析失败 ⇒ 400（不得静默当永久）；
//   - 成功删除后必须**持久化**（store 未装配时静默跳过，不得因此失败）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
)

// skFixture 是凭据管理面夹具：admin（alice）+ 普通用户（bob）各带一条 SK。
type skFixture struct {
	svc     *Service
	ring    *accesskey.Ring
	bobSKID string
}

// newSKFixture 构造夹具。
func newSKFixture(t *testing.T) *skFixture {
	t.Helper()
	ring := accesskey.NewRing()
	if _, _, err := ring.AddRegistration("AK-ALICE-ADMIN", "alice", skBytes(0x01), nil, accesskey.RoleAdmin, 0); err != nil {
		t.Fatalf("AddRegistration(alice): %v", err)
	}
	if err := ring.UpsertAK("AK-BOB-USER", "bob"); err != nil {
		t.Fatalf("UpsertAK(bob): %v", err)
	}
	bobID, err := ring.AddKey("AK-BOB-USER", skBytes(0x02))
	if err != nil {
		t.Fatalf("AddKey(bob): %v", err)
	}
	// 无关的第三方 AK（用于「非本人且非 admin ⇒ 404」）。
	if err := ring.UpsertAK("AK-CAROL-USER", "carol"); err != nil {
		t.Fatalf("UpsertAK(carol): %v", err)
	}
	if _, err := ring.AddKey("AK-CAROL-USER", skBytes(0x03)); err != nil {
		t.Fatalf("AddKey(carol): %v", err)
	}
	return &skFixture{svc: NewForTest(ring), ring: ring, bobSKID: bobID}
}

// call 构造带 actor + 路径参数的请求并驱动 handler。
func call(t *testing.T, h http.HandlerFunc, method, actor string, pathVals map[string]string, body string) (int, string) {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	var r *http.Request
	if rdr != nil {
		r = httptest.NewRequest(method, "/api/credentials", rdr)
	} else {
		r = httptest.NewRequest(method, "/api/credentials", nil)
	}
	for k, v := range pathVals {
		r.SetPathValue(k, v)
	}
	if actor != "" {
		r = r.WithContext(authn.WithActor(r.Context(), actor))
	}
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec.Code, rec.Body.String()
}

// TestSkList_PermissionIs404NotForbidden：本人或 admin 可列；其它 ⇒ **404**（不泄露存在性）。
func TestSkList_PermissionIs404NotForbidden(t *testing.T) {
	t.Parallel()
	f := newSKFixture(t)

	// 本人（actor 即 AK 身份）可列自己的。
	code, body := call(t, f.svc.HandleSkList, http.MethodGet, "AK-BOB-USER", map[string]string{"ak": "AK-BOB-USER"}, "")
	if code != http.StatusOK {
		t.Fatalf("本人应 200，got %d（%s）", code, body)
	}
	var resp SkListResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("回包必须可解析: %v（%s）", err, body)
	}
	if resp.AK != "AK-BOB-USER" || resp.Total != 1 || resp.Admin {
		t.Fatalf("本人列表字段不对: %+v", resp)
	}
	if len(resp.SKs) != 1 || resp.SKs[0].SKID != f.bobSKID {
		t.Fatalf("应列出本人的那条 SK: %+v", resp.SKs)
	}
	// SK 明文必须**不在**回包里（只给 wrapped 信封）。
	if strings.Contains(body, strings.Repeat("02", 32)) {
		t.Fatalf("回包不得包含 SK 明文: %s", body)
	}

	// admin 可列他人。
	code, body = call(t, f.svc.HandleSkList, http.MethodGet, "AK-ALICE-ADMIN", map[string]string{"ak": "AK-BOB-USER"}, "")
	if code != http.StatusOK {
		t.Fatalf("admin 应 200，got %d（%s）", code, body)
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("回包必须可解析: %v", err)
	}
	if !resp.Admin {
		t.Fatal("admin 查看时 Admin 标记必须为 true（前端据此显示管理操作）")
	}

	// 无关用户 ⇒ 404（不是 403：403 泄露「该 AK 存在」）。
	code, _ = call(t, f.svc.HandleSkList, http.MethodGet, "AK-CAROL-USER", map[string]string{"ak": "AK-BOB-USER"}, "")
	if code != http.StatusNotFound {
		t.Fatalf("无关用户应 404（不泄露存在性），got %d", code)
	}
	// 未认证 ⇒ 404。
	code, _ = call(t, f.svc.HandleSkList, http.MethodGet, "", map[string]string{"ak": "AK-BOB-USER"}, "")
	if code != http.StatusNotFound {
		t.Fatalf("未认证应 404，got %d", code)
	}
	// 目标 AK 不存在 ⇒ 404。
	code, _ = call(t, f.svc.HandleSkList, http.MethodGet, "AK-ALICE-ADMIN", map[string]string{"ak": "AK-NOPE"}, "")
	if code != http.StatusNotFound {
		t.Fatalf("目标不存在应 404，got %d", code)
	}
}

// TestSkDelete_RevokesAndIsIdempotent：删除后条目消失；重复删除 ⇒ 404（幂等语义）。
func TestSkDelete_RevokesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newSKFixture(t)
	vals := map[string]string{"ak": "AK-BOB-USER", "skID": f.bobSKID}

	code, body := call(t, f.svc.HandleSkDelete, http.MethodDelete, "AK-BOB-USER", vals, "")
	if code != http.StatusOK {
		t.Fatalf("本人删除自己的 SK 应 200，got %d（%s）", code, body)
	}
	// 删掉后 Ring 里该条目必须消失（吊销生效）。
	key, ok := f.ring.GetKey("AK-BOB-USER")
	if !ok {
		t.Fatal("AK 本身不应被删（只删条目）")
	}
	for _, e := range key.Entries {
		if e.ID == f.bobSKID {
			t.Fatal("条目应已被删除（吊销未生效）")
		}
	}
	// 重复删除 ⇒ 404。
	code, _ = call(t, f.svc.HandleSkDelete, http.MethodDelete, "AK-BOB-USER", vals, "")
	if code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，got %d", code)
	}
	// 无关用户 ⇒ 404（且不得真的删掉）。
	code, _ = call(t, f.svc.HandleSkDelete, http.MethodDelete, "AK-CAROL-USER", vals, "")
	if code != http.StatusNotFound {
		t.Fatalf("无关用户应 404，got %d", code)
	}
}

// TestSkExpire_SetsAndClearsDeadline：RFC3339 设置截止；空串恢复永久；非法时间 400。
func TestSkExpire_SetsAndClearsDeadline(t *testing.T) {
	t.Parallel()
	f := newSKFixture(t)
	vals := map[string]string{"ak": "AK-BOB-USER", "skID": f.bobSKID}

	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	code, body := call(t, f.svc.HandleSkExpire, http.MethodPost, "AK-BOB-USER", vals, `{"until":"`+until+`"}`)
	if code != http.StatusOK {
		t.Fatalf("设置截止应 200，got %d（%s）", code, body)
	}
	key, _ := f.ring.GetKey("AK-BOB-USER")
	if len(key.Entries) != 1 || key.Entries[0].ExpiresAt.IsZero() {
		t.Fatalf("ExpiresAt 应被设置: %+v", key.Entries)
	}

	// 空串 ⇒ 恢复永久有效（零值）。
	code, body = call(t, f.svc.HandleSkExpire, http.MethodPost, "AK-BOB-USER", vals, `{"until":""}`)
	if code != http.StatusOK {
		t.Fatalf("清空截止应 200，got %d（%s）", code, body)
	}
	key, _ = f.ring.GetKey("AK-BOB-USER")
	if !key.Entries[0].ExpiresAt.IsZero() {
		t.Fatalf("空串应恢复永久有效，got %v", key.Entries[0].ExpiresAt)
	}

	// 非法时间 ⇒ 400（不得静默当永久）。
	code, body = call(t, f.svc.HandleSkExpire, http.MethodPost, "AK-BOB-USER", vals, `{"until":"not-a-time"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("非法 until 应 400，got %d（%s）", code, body)
	}
	if !strings.Contains(body, "RFC3339") {
		t.Fatalf("文案应点明格式要求，got %s", body)
	}
	// 条目不存在 ⇒ 404。
	code, _ = call(t, f.svc.HandleSkExpire, http.MethodPost, "bob",
		map[string]string{"ak": "AK-BOB-USER", "skID": "skey-nope"}, `{"until":""}`)
	if code != http.StatusNotFound {
		t.Fatalf("条目不存在应 404，got %d", code)
	}
}

// TestAkList_AdminOnlyAndNoPlaintextSK：仅 admin；回包不下发明文 SK。
func TestAkList_AdminOnlyAndNoPlaintextSK(t *testing.T) {
	t.Parallel()
	f := newSKFixture(t)

	// 非 admin ⇒ 403（本端点是「管理视图」，403 不泄露单个 AK 信息）。
	code, _ := call(t, f.svc.HandleAkList, http.MethodGet, "AK-BOB-USER", nil, "")
	if code != http.StatusForbidden {
		t.Fatalf("非 admin 应 403，got %d", code)
	}
	// 未认证 ⇒ 403。
	code, _ = call(t, f.svc.HandleAkList, http.MethodGet, "", nil, "")
	if code != http.StatusForbidden {
		t.Fatalf("未认证应 403，got %d", code)
	}

	code, body := call(t, f.svc.HandleAkList, http.MethodGet, "AK-ALICE-ADMIN", nil, "")
	if code != http.StatusOK {
		t.Fatalf("admin 应 200，got %d（%s）", code, body)
	}
	// 明文 SK（64-hex）不得出现在列表回包。
	for _, plain := range []string{strings.Repeat("01", 32), strings.Repeat("02", 32)} {
		if strings.Contains(body, plain) {
			t.Fatalf("AK 列表不得下发明文 SK: %s", body)
		}
	}
}

// TestPersistCredentials_NoStoreIsNoop：store 未装配 ⇒ 静默 nil（不得因此失败）。
func TestPersistCredentials_NoStoreIsNoop(t *testing.T) {
	t.Parallel()
	svc := NewForTest(accesskey.NewRing())
	if err := svc.PersistCredentials(); err != nil {
		t.Fatalf("纯内存场景应跳过持久化并返回 nil，got %v", err)
	}
	// nil Service ⇒ 明确哨兵（调用方据此记审计）。
	var nilSvc *Service
	if err := nilSvc.PersistCredentials(); err == nil {
		t.Fatal("nil Service 应返回 ErrCredentialRingUnavailable")
	}
}
