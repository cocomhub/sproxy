// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// create_request_test.go 覆盖「建用户卷」请求的**无副作用静态校验**与 owner-only ACL
// （`decodeCreateUserVolumeRequest` / `ownerOnlyACL` 此前 0%）。
//
// 两条判据都属于「错了不报错、只放松安全」的类型：
//   - **卷名必须先于任何路径拼接被校验**：`limitPath` 由 `req.Name` 拼出，名字含 `/`、`..`
//     时会读到 meta 目录之外的 `*.limit`（读失败直接 500，且错误码与顺序都不当）；
//   - **新卷必须注入 owner-only ACL**：注入零值 ACL 会让 `volume.Authorize` 对**任意 owner**
//     恒真 ⇒ 跨 owner 枚举 / 写滥用 / 封装成链（评审 S1）。
//
// 另外 `type: enclosure` 是**内部装配机制**而非可建卷类型，必须显式拒绝并给出正确写法，
// 否则会掉到 `NewBackend` 的「类型未注册」错误，客户端无从判断该怎么改。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// decodeReq 用给定 JSON 请求体驱动解码闸门。
func decodeReq(t *testing.T, body string) (createUserVolumeRequest, int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
	req, ok := decodeCreateUserVolumeRequest(rec, r)
	if ok {
		return req, rec.Code, rec.Body.String()
	}
	return req, rec.Code, rec.Body.String()
}

// TestDecodeCreateUserVolumeRequest_InvalidJSON：非法 JSON ⇒ 400 且文案含解析原因。
func TestDecodeCreateUserVolumeRequest_InvalidJSON(t *testing.T) {
	t.Parallel()
	_, code, body := decodeReq(t, `{not json`)
	if code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400，got %d", code)
	}
	if !strings.Contains(body, "请求体非法") {
		t.Fatalf("文案应点明请求体非法，got %s", body)
	}
}

// TestDecodeCreateUserVolumeRequest_RequiredFields：缺 name / type ⇒ 400。
func TestDecodeCreateUserVolumeRequest_RequiredFields(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{}`, `{"name":"v1"}`, `{"type":"s3"}`} {
		_, code, out := decodeReq(t, body)
		if code != http.StatusBadRequest || !strings.Contains(out, "name/type 必填") {
			t.Fatalf("body=%s 应 400 且提示必填，got %d（%s）", body, code, out)
		}
	}
}

// TestDecodeCreateUserVolumeRequest_RejectsEnclosureType：`type: enclosure` ⇒ 400 且**指路**。
func TestDecodeCreateUserVolumeRequest_RejectsEnclosureType(t *testing.T) {
	t.Parallel()
	_, code, out := decodeReq(t, `{"name":"enc1","type":"enclosure"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("enclosure 类型应 400，got %d", code)
	}
	// 文案必须告诉用户正确写法（wrapper 类型 + extra.target），否则只报「不支持」等于没帮上。
	for _, want := range []string{"内部装配机制", "wrapper", "extra.target"} {
		if !strings.Contains(out, want) {
			t.Fatalf("文案应包含 %q（指路），got %s", want, out)
		}
	}
}

// TestDecodeCreateUserVolumeRequest_RejectsIllegalName：名字含分隔符 / `..` / 保留字符 ⇒ 400。
func TestDecodeCreateUserVolumeRequest_RejectsIllegalName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a/b", `a\b`, "..", ".", "a:b", "a*b"} {
		body := `{"name":"` + name + `","type":"secretdata"}`
		_, code, out := decodeReq(t, body)
		if code != http.StatusBadRequest || !strings.Contains(out, "卷名非法") {
			t.Fatalf("name=%q 应 400 且提示卷名非法，got %d（%s）", name, code, out)
		}
	}
}

// TestDecodeCreateUserVolumeRequest_AcceptsValid：合法请求 ⇒ ok 且不写响应。
func TestDecodeCreateUserVolumeRequest_AcceptsValid(t *testing.T) {
	t.Parallel()
	req, code, out := decodeReq(t, `{"name":"vault1","type":"secretdata","capacity":1024,
		"extra":{"target":"main/videos"}}`)
	if req.Name != "vault1" || req.Type != "secretdata" || req.Capacity != 1024 {
		t.Fatalf("字段解析不对: %+v", req)
	}
	if req.Extra["target"] != "main/videos" {
		t.Fatalf("extra 必须原样保留: %+v", req.Extra)
	}
	// 闸门成功时不写响应（调用方还要继续处理）。
	if code != http.StatusOK || out != "" {
		t.Fatalf("通过闸门时不应写响应，got %d（%s）", code, out)
	}
}

// TestOwnerOnlyACL_OnlyOwnerAuthorized：新卷 ACL 必须是 owner-only（防跨 owner 访问）。
func TestOwnerOnlyACL_OnlyOwnerAuthorized(t *testing.T) {
	t.Parallel()
	acl := ownerOnlyACL("alice")
	v := volume.Volume{Name: "v1", ACL: acl}
	if !v.Authorize("alice") {
		t.Fatal("owner 本人必须可访问")
	}
	if v.Authorize("bob") {
		t.Fatal("非 owner 必须被拒（零值 ACL 会让任意 owner 恒真 ⇒ 跨 owner 枚举/写滥用）")
	}
	if v.Authorize("") {
		t.Fatal("空 owner（匿名）必须被拒")
	}
	if acl.Mode != volume.ModeAllow {
		t.Fatalf("ACL Mode 必须是 allow，got %q", acl.Mode)
	}
	if len(acl.Owners) != 1 {
		t.Fatalf("白名单只能有 owner 一人，got %v", acl.Owners)
	}
	// 不同 owner 的 ACL 必须互相独立（不得共享同一个 map）。
	other := ownerOnlyACL("bob")
	other.Owners["carol"] = struct{}{}
	if _, leaked := acl.Owners["carol"]; leaked {
		t.Fatal("ACL 白名单不得跨调用共享（否则一处授权全局生效）")
	}
}
