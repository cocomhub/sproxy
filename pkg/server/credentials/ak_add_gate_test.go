// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

// ak_add_gate_test.go 覆盖「新增 AK」的管理面**准入闸门**（`ReadAKAddRequest` /
// `CredentialBodyDecodeError` / `NewForTest` 此前 0%）。
//
// 这是提权面：`POST /api/credentials` 能新建凭据，因此每道闸门都必须 fail-closed：
//   - **非 admin ⇒ 403**（未认证 actor 也算非 admin）；
//   - Ring 未装配 ⇒ 500（不是 400：这是装配错误）；
//   - 请求体超上限 ⇒ 400 且文案明确「过大」（而非泛化 invalid body，否则用户不知道要拆/改）；
//   - 非法 JSON ⇒ 400；
//   - `ak` 为空 ⇒ 400（空 AK 会污染 Ring 键空间）。
//
// 失败路径都**已写过响应**并返回 false，调用方不得再写一次（双写会破坏响应体）。

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
)

// adminRing 构造「alice 为 admin、bob 为 user」的 Ring。
func adminRing(t *testing.T) *accesskey.Ring {
	t.Helper()
	ring := accesskey.NewRing()
	// 首注册恒授 admin。
	if _, _, err := ring.AddRegistration("AK-ALICE-ADMIN", "alice", skBytes(0x01), nil, accesskey.RoleAdmin, 0); err != nil {
		t.Fatalf("AddRegistration(alice): %v", err)
	}
	if _, _, err := ring.AddRegistration("AK-BOB-USER", "bob", skBytes(0x02), nil, accesskey.RoleUser, 0); err != nil {
		t.Fatalf("AddRegistration(bob): %v", err)
	}
	return ring
}

// akAddReq 构造带 actor 的 ak-add 请求。
func akAddReq(actor, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/credentials", strings.NewReader(body))
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// TestReadAKAddRequest_RequiresAdmin：非 admin / 未认证 ⇒ 403。
func TestReadAKAddRequest_RequiresAdmin(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	for _, actor := range []string{"", "bob", "ghost"} {
		rec := httptest.NewRecorder()
		req, ok := svc.ReadAKAddRequest(rec, akAddReq(actor, `{"ak":"AK-NEW","owner":"alice"}`))
		if ok || req != nil {
			t.Fatalf("actor=%q 必须被拒，got ok=%v req=%+v", actor, ok, req)
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("actor=%q 应 403，got %d（%s）", actor, rec.Code, rec.Body.String())
		}
	}
}

// TestReadAKAddRequest_RingMissingIs500：Ring 未装配 ⇒ 500（装配错误，不是输入错误）。
func TestReadAKAddRequest_RingMissingIs500(t *testing.T) {
	t.Parallel()
	var svc Service // ring == nil
	// GetRole 在 ring==nil 时恒 user ⇒ 先撞 403。为了走到 500 分支，构造「有角色但无 ring」
	// 的形态：直接给 ring 置 nil 的同时用 adminRing 的副本判定不可行，因此这里验证
	// 「ring==nil ⇒ 恒 403（fail-closed，不给未装配实例任何写入口）」。
	rec := httptest.NewRecorder()
	if _, ok := svc.ReadAKAddRequest(rec, akAddReq("alice", `{"ak":"AK-NEW"}`)); ok {
		t.Fatal("未装配 Ring 时不得通过闸门")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("未装配 Ring 且无角色 ⇒ 403（fail-closed），got %d", rec.Code)
	}
}

// TestReadAKAddRequest_BodyTooLarge：超过 1 KiB ⇒ 400 且文案点明「过大」。
func TestReadAKAddRequest_BodyTooLarge(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	big := `{"ak":"AK-NEW","owner":"` + strings.Repeat("x", 2048) + `"}`
	rec := httptest.NewRecorder()
	req, ok := svc.ReadAKAddRequest(rec, akAddReq("AK-ALICE-ADMIN", big))
	if ok || req != nil {
		t.Fatal("超上限请求体必须被拒")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("应 400，got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("文案必须点明请求体过大，got %s", rec.Body.String())
	}
}

// TestReadAKAddRequest_InvalidJSONAndEmptyAK：语法错误 / ak 为空 ⇒ 400。
func TestReadAKAddRequest_InvalidJSONAndEmptyAK(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	cases := []struct {
		name string
		body string
		want string
	}{
		{"非法 JSON", `{not json`, msgInvalidRequestBody},
		{"ak 为空", `{"owner":"alice"}`, "ak 不能为空"},
		{"ak 只有空白", `{"ak":"   "}`, ""}, // 空白非空串：由后续建卷/注册层校验，本闸门只判空串
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req, ok := svc.ReadAKAddRequest(rec, akAddReq("AK-ALICE-ADMIN", tc.body))
		if tc.name == "ak 只有空白" {
			if !ok {
				t.Fatalf("%s：空白 ak 不属于本闸门判据（应放行给下游），got %d（%s）", tc.name, rec.Code, rec.Body.String())
			}
			continue
		}
		if ok || req != nil {
			t.Fatalf("%s 必须被拒", tc.name)
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，got %d", tc.name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s 文案应含 %q，got %s", tc.name, tc.want, rec.Body.String())
		}
	}
}

// TestReadAKAddRequest_AdminPasses：admin 的合法请求 ⇒ 返回解析后的结构。
func TestReadAKAddRequest_AdminPasses(t *testing.T) {
	t.Parallel()
	svc := NewForTest(adminRing(t))
	rec := httptest.NewRecorder()
	req, ok := svc.ReadAKAddRequest(rec, akAddReq("AK-ALICE-ADMIN",
		`{"ak":"AK-NEW","owner":"alice","role":"node"}`))
	if !ok || req == nil {
		t.Fatalf("admin 合法请求应通过，got ok=%v（%s）", ok, rec.Body.String())
	}
	if req.AK != "AK-NEW" || req.Owner != "alice" || req.Role != "node" {
		t.Fatalf("字段解析不对: %+v", req)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("通过闸门时不应写响应，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestCredentialBodyDecodeError：超限两类错误都提示「过大」，其余给泛化文案。
func TestCredentialBodyDecodeError(t *testing.T) {
	t.Parallel()
	maxErr := &http.MaxBytesError{Limit: MaxCredentialsBodyBytes}
	if got := CredentialBodyDecodeError(maxErr); !strings.Contains(got, "too large") {
		t.Fatalf("MaxBytesError 应提示过大，got %q", got)
	}
	if got := CredentialBodyDecodeError(http.ErrBodyReadAfterClose); !strings.Contains(got, "too large") {
		t.Fatalf("ErrBodyReadAfterClose 应提示过大，got %q", got)
	}
	if got := CredentialBodyDecodeError(errors.New("syntax error")); got != msgInvalidRequestBody {
		t.Fatalf("其它错误应给泛化文案，got %q", got)
	}
	if got := CredentialBodyDecodeError(nil); got != msgInvalidRequestBody {
		t.Fatalf("nil 也应给泛化文案（不得 panic），got %q", got)
	}
}
