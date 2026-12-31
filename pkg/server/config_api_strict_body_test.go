// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"strings"
	"testing"
)

// TestConfig_UpdateStrictBody 配置更新请求体必须严格解析：未知字段 / 尾随 JSON 或垃圾
// ⇒ 400（不得在忽略拼错字段的同时应用其它字段或静默接受尾随内容）。
func TestConfig_UpdateStrictBody(t *testing.T) {
	t.Parallel()
	url, _, _ := newTestServerWithAllRoutesAndHandlers(t, nil)
	cases := []struct{ name, body string }{
		{"unknown_field", `{"log_level":"info","max_storage_byte":1024}`},
		{"trailing_json", `{"log_level":"info"}{"log_level":"debug"}`},
		{"trailing_garbage", `{"log_level":"info"}garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPut, url+"/api/config", strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(headerContentType, contentTypeJSON)
			resp, err := testHTTPClient(t).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400", c.name, resp.StatusCode)
			}
		})
	}
}
