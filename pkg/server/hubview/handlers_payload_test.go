// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hubview

// handlers_payload_test.go 覆盖 hub 视图两个列表端点的**回包契约**（`NodesHandler` 15%、
// `ServicesHandler` 11.5%、`nodeRTTMs` 33%）。
//
// 这些字段是 WebUI 拓扑与 mesh 选路的输入，写错不会报错但会让运维/路由做错判断：
//   - `rtt_ms` 必须用 **-1 表达「未采样」**（用 0 会假报「延迟极低」）；
//   - 无观测面的节点质量必须是 `unknown`，**不得** `healthy`（伪造健康结论）；
//   - 服务列表必须按质量**升序**（healthy → degraded → stale）且同档按节点名稳定排序，
//     否则客户端「取第一个可用服务」会随机选中劣化节点；
//   - hub 未启用 ⇒ 404（而不是 200 + 空数组：后者会让 UI 显示「无节点」而非「hub 未启用」）。

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// quietSvc 构造只注入路由表的 Service。
func quietSvc(mrt *hub.MeshRouteTable) *Service {
	var rt func() *hub.MeshRouteTable
	if mrt != nil {
		rt = func() *hub.MeshRouteTable { return mrt }
	}
	return New(Deps{
		RouteTable: rt,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

// getJSON 发一次 GET 并解析 JSON 数组。
func getJSON(t *testing.T, h http.HandlerFunc, target string) (int, []map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包必须是 JSON 数组: %v（%s）", err, rec.Body.String())
	}
	return rec.Code, out
}

// TestNodesHandler_HubDisabledIs404：hub 未启用 ⇒ 404（不得 200 + 空数组）。
func TestNodesHandler_HubDisabledIs404(t *testing.T) {
	t.Parallel()
	svc := quietSvc(nil)
	rec := httptest.NewRecorder()
	svc.NodesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/hub/nodes", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("hub 未启用应 404，got %d（%s）", rec.Code, rec.Body.String())
	}
	// 服务列表同口径。
	rec2 := httptest.NewRecorder()
	svc.ServicesHandler(rec2, httptest.NewRequest(http.MethodGet, "/api/hub/services", nil))
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("hub 未启用时服务列表应 404，got %d", rec2.Code)
	}
}

// TestNodesHandler_PayloadContract：节点回包字段（rtt -1 / quality unknown / vip 省略）。
func TestNodesHandler_PayloadContract(t *testing.T) {
	t.Parallel()
	mrt := hub.NewMeshRouteTable()
	mrt.Add("", hub.NodeInfo{ID: "node-nomux", Addr: "127.0.0.1:9000", Connected: time.Now()}, nil)
	svc := quietSvc(mrt)

	code, nodes := getJSON(t, svc.NodesHandler, "/api/hub/nodes")
	if code != http.StatusOK {
		t.Fatalf("应 200，got %d", code)
	}
	if len(nodes) != 1 {
		t.Fatalf("应返回 1 个节点，got %v", nodes)
	}
	n := nodes[0]
	if n["id"] != "node-nomux" {
		t.Fatalf("id 字段不对: %v", n)
	}
	// 无 mux ⇒ 无采样 ⇒ rtt_ms 必须是 -1（不得 0）。
	if rtt, ok := n["rtt_ms"].(float64); !ok || rtt != -1 {
		t.Fatalf("无 mux 时 rtt_ms 必须是 -1（不得 0 假报健康），got %v", n["rtt_ms"])
	}
	// 无 mux ⇒ 无观测面 ⇒ quality 必须 unknown。
	if n["quality"] != "unknown" {
		t.Fatalf("无 mux 时 quality 必须是 unknown，got %v", n["quality"])
	}
	// 无虚拟 IP ⇒ 字段省略（omitempty）。
	if _, present := n["virtual_ip"]; present {
		t.Fatalf("无虚拟 IP 时不得出现 virtual_ip 字段: %v", n)
	}
	if n["addr"] != "127.0.0.1:9000" {
		t.Fatalf("addr 应透传，got %v", n["addr"])
	}
}

// TestNodeRTTMs_NoSampleIsMinusOne：无 mux / 无采样 ⇒ -1（显式未知）。
func TestNodeRTTMs_NoSampleIsMinusOne(t *testing.T) {
	t.Parallel()
	if got := nodeRTTMs(hub.NodeInfo{ID: "n"}); got != -1 {
		t.Fatalf("无 mux 应 -1，got %d", got)
	}
}

// TestServicesHandler_SortsByQualityThenNode：质量升序 + 同档按节点名稳定排序。
func TestServicesHandler_SortsByQualityThenNode(t *testing.T) {
	t.Parallel()
	mrt := hub.NewMeshRouteTable()
	// 有 mux 且无重传/错误 ⇒ healthy；无 mux ⇒ unknown（排序在后）。
	a, _ := xfertest.Pipe()
	m := mux.New(a, mux.RoleDialer)
	t.Cleanup(func() { _ = m.Close() })
	// `MeshRouteTable.Add(mesh, info, svcs)` 是唯一入口（内部再落到 RouteTable）。
	mrt.Add("", hub.NodeInfo{ID: "node-a", Mux: m, Connected: time.Now()},
		[]hub.Service{{Name: "ssh", Addr: "127.0.0.1:22"}})
	mrt.Add("", hub.NodeInfo{ID: "node-b-nomux", Connected: time.Now()},
		[]hub.Service{{Name: "web", Addr: "127.0.0.1:80"}})
	svc := quietSvc(mrt)

	code, svcs := getJSON(t, svc.ServicesHandler, "/api/hub/services")
	if code != http.StatusOK {
		t.Fatalf("应 200，got %d", code)
	}
	if len(svcs) != 2 {
		t.Fatalf("应返回 2 条服务，got %v", svcs)
	}
	// 首条必须是质量更好的那条（unknown 的排序权重与 stale 同档，排在 healthy 之后）。
	if svcs[0]["node"] != "node-a" {
		t.Fatalf("healthy 服务应排在前，got %v", svcs)
	}
	if svcs[0]["quality"] != "healthy" || svcs[1]["quality"] != "unknown" {
		t.Fatalf("质量字段不对: %v", svcs)
	}
	// 每条都必须带 name/node（客户端选路依据）。
	for _, s := range svcs {
		if s["name"] == "" || s["node"] == "" {
			t.Fatalf("服务条目必须带 name/node: %v", s)
		}
	}
}
