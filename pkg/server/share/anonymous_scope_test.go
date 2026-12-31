// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestHandleListRevoke_AnonymousCannotSeeOtherOwners 锁定未认证（actor 为空 → anonymous
// 租户）不得借 Store 的 admin 语义（owner="" 表示不限制）列出/撤销其他 owner 的分享：
// 旧实现把空 actor 原样传给 Store.List/Revoke ⇒ 匿名请求可看到并撤销 alice 的分享 token。
func TestHandleListRevoke_AnonymousCannotSeeOtherOwners(t *testing.T) {
	t.Parallel()
	st := NewStore(slog.New(slog.DiscardHandler))
	alice, err := st.Create(Spec{Filename: "alice.txt", TenantID: "alice", Rel: "user/alice.txt", Owner: "alice", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create alice: %v", err)
	}
	anon, err := st.Create(Spec{Filename: "anon.txt", TenantID: "anonymous", Rel: "user/anon.txt", Owner: "", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create anon: %v", err)
	}
	svc := &Service{store: st}

	rec := httptest.NewRecorder()
	svc.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/shares", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d", rec.Code)
	}
	var body struct {
		Shares []struct {
			Token string `json:"token"`
		} `json:"shares"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Shares) != 1 || body.Shares[0].Token != anon.Token {
		t.Fatalf("匿名列表只能见自身(anonymous/owner-empty)分享，got %+v", body.Shares)
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/shares/"+alice.Token, nil)
	delReq.SetPathValue("token", alice.Token)
	delRec := httptest.NewRecorder()
	svc.HandleRevoke(delRec, delReq)
	if delRec.Code != http.StatusNotFound {
		t.Fatalf("匿名撤销 alice 分享应 404, got %d body=%s", delRec.Code, delRec.Body.String())
	}
	if st.Peek(alice.Token) == nil {
		t.Fatal("alice 的分享不得被匿名撤销")
	}
}
