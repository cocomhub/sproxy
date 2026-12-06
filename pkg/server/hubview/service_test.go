// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hubview

import (
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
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

// TestQualityFor_NoObservabilityIsUnknown 「没有 mux（无观测面）」必须报 unknown，不得报 healthy。
//
// 判据：同一视图的 `rtt_ms` 用 -1 表达「未采样」；`quality` 若在判据完全缺席时报 healthy，
// 就是**伪造健康结论**（故障时反而最容易被误判为一切正常）。
func TestQualityFor_NoObservabilityIsUnknown(t *testing.T) {
	t.Parallel()
	mrt := hub.NewMeshRouteTable()
	mrt.Add("", hub.NodeInfo{ID: "node-nomux", Connected: time.Now()}, nil) // 无 mux = 无观测面
	s := New(Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), RouteTable: func() *hub.MeshRouteTable { return mrt }})

	got := s.QualityFor("node-nomux", "")
	if got == "healthy" {
		t.Fatalf("无 mux 时 QualityFor 报 healthy = 伪造健康；期望 unknown")
	}
	if got != "unknown" {
		t.Fatalf("QualityFor = %q, want unknown", got)
	}
	if rank := QualityRank(got); rank != 2 {
		t.Fatalf("unknown 的排序权重应为 2（与 stale 同档），got %d", rank)
	}
}
