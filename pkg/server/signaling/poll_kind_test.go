// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package signaling

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestSignalPoll_RejectsUnknownKind 未知 kind 过滤值必须 400（旧实现按空匹配处理并等待
// 整个 pollTimeout 后返回 200 空数组——非法参数被静默忽略且请求被无谓挂住）。
func TestSignalPoll_RejectsUnknownKind(t *testing.T) {
	t.Parallel()
	b := newSignalTestBroker(t)
	b.pollTimeout = 10 * time.Millisecond
	mux := signalTestMux(b)
	req := signalReq(http.MethodGet, "/api/signal/poll/peer-a?kind=bogus", "peer-a", "")
	rec := httptest.NewRecorder()
	start := time.Now()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知 kind 必须 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	if time.Since(start) > time.Second {
		t.Fatalf("非法 kind 应 fail-fast，耗时 %v", time.Since(start))
	}
}
