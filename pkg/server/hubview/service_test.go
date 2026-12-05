// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hubview

import (
	"net/http"
	"testing"
)

// TestDeps_NilSafe 全部 Deps 为 nil 时构造与调用不得 panic（未装配路径）。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.routeTable() != nil {
		t.Fatal("nil RouteTable() 应返回 nil")
	}
	if got := s.QualityFor("node-1", ""); got != "stale" {
		t.Fatalf("无路由表时 QualityFor = %q，期望 stale（不得 panic、不得伪装 healthy）", got)
	}
}

// TestQualityRank_Order 质量分档排序权重：healthy < degraded < stale。
func TestQualityRank_Order(t *testing.T) {
	t.Parallel()
	if QualityRank("healthy") >= QualityRank("degraded") {
		t.Error("healthy 权重应小于 degraded")
	}
	if QualityRank("degraded") >= QualityRank("stale") {
		t.Error("degraded 权重应小于 stale")
	}
}

// TestMesh_NilSafe 未注入 Mesh 时返回空串（默认 mesh），且不影响请求处理。
func TestMesh_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	r, err := http.NewRequest(http.MethodGet, "/api/hub/nodes", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	// 通过 Handler 走一遍未装配路径：路由表 nil ⇒ 404/错误响应，但不得 panic。
	rec := &recordingWriter{}
	s.NodesHandler(rec, r)
	if rec.code == 0 {
		t.Fatal("NodesHandler 未写响应")
	}
}

// recordingWriter 是最小 ResponseWriter。
type recordingWriter struct {
	code int
	body []byte
}

func (w *recordingWriter) Header() http.Header { return http.Header{} }
func (w *recordingWriter) Write(b []byte) (int, error) {
	w.body = append(w.body, b...)
	return len(b), nil
}
func (w *recordingWriter) WriteHeader(code int) { w.code = code }
