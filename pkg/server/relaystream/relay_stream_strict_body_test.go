// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package relaystream

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRelayStream_StrictBody 中继流请求体必须严格解析：未知字段 / 尾随 JSON 或垃圾
// ⇒ 400（不得在解析出 target/addr 后继续路由/拨号）。
func TestRelayStream_StrictBody(t *testing.T) {
	t.Parallel()
	const valid = `{"target":"node-a","addr":"127.0.0.1:9000","type":"tcp"}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"target":"node-a","addr":"127.0.0.1:9000","type":"tcp","typo":1}`},
		{"trailing_json", valid + `{"target":"node-b"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := &RelayStreamHandler{}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/relay/stream", strings.NewReader(c.body))
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
		})
	}
}
