// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ServeRequest 把一次请求**同步**喂给 handler，返回 recorder（含状态码/头/体）。
//
// 与 `handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(...))` 的差别只有两点，
// 而这两点正是每个调用点此前各写一遍的原因：
//   - 支持注入 `ctx`（取消/超时/审计追踪场景必须带自己的 context）；
//   - `body == nil` 时传 nil 而不是空 reader（部分 handler 用 `r.Body == http.NoBody` 判空）。
//
// 为什么收敛（2026-12-09）：`doSettingsReq` 这个形态在 `pkg/server`（30 处调用）与
// `pkg/server/volumecache`（15 处）各有一份**逐字相同**的实现。
func ServeRequest(t *testing.T, h http.Handler, ctx context.Context, method, target string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == nil {
		req = httptest.NewRequestWithContext(ctx, method, target, nil)
	} else {
		req = httptest.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
