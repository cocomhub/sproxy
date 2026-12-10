// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"context"
	"io"
	"net/http"
	"testing"
)

type serveCtxKey struct{}

// TestServeRequest 钉住两个差异点：**ctx 被透传**（取消/超时/追踪依赖它）、
// **body==nil 时请求体为空**（部分 handler 用 r.Body 判空）。
func TestServeRequest(t *testing.T) {
	t.Parallel()

	var gotCtx, gotBody string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCtx, _ = r.Context().Value(serveCtxKey{}).(string)
		if r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
		} else {
			gotBody = "<nil-body>"
		}
		w.WriteHeader(http.StatusAccepted)
	})

	ctx := context.WithValue(context.Background(), serveCtxKey{}, "v")
	rec := ServeRequest(t, h, ctx, http.MethodPost, "/x", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d，want 202（handler 的状态码必须进 recorder）", rec.Code)
	}
	if gotCtx != "v" {
		t.Fatalf("ctx 未透传: %q", gotCtx)
	}
	if gotBody != "" && gotBody != "<nil-body>" {
		t.Fatalf("nil body 期望空，got %q", gotBody)
	}

	ServeRequest(t, h, context.Background(), http.MethodPost, "/x", []byte("payload"))
	if gotCtx != "" {
		t.Fatalf("第二个请求的 ctx 应为空值，got %q", gotCtx)
	}
	if gotBody != "payload" {
		t.Fatalf("body 未透传: %q", gotBody)
	}
}
