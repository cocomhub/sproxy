// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"testing"
)

// TestRegister_StrictBody 公开注册端点请求体必须严格解析：未知字段 / 尾随 JSON 或垃圾
// ⇒ 400，且不得注册凭据（旧实现会忽略多余内容并注册成功）。
func TestRegister_StrictBody(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body string }{
		{"unknown_field", `{"owner":"strict-unknown","typo":1}`},
		{"trailing_json", `{"owner":"strict-trail"}{"owner":"x"}`},
		{"trailing_garbage", `{"owner":"strict-garbage"}garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, _, ring := newRegisterTestServer(t, nil)
			code, body := serveRegister(t, h, loopRemoteV4, []byte(c.body))
			if code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, code, body)
			}
			if ring.Len() != 0 {
				t.Fatalf("%s：非法请求体不得注册凭据（ring len=%d）", c.name, ring.Len())
			}
		})
	}
}
