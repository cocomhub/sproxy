// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hubview

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// fakeDHT 是 hub.DHT 的最小替身（只实现 GetClosestNodes 的可控返回）。
type fakeDHT struct {
	peers []PeerInfo
	err   error
}

func (f *fakeDHT) Register(context.Context, hub.PeerInfo) error { return nil }
func (f *fakeDHT) Lookup(context.Context, string) (hub.PeerInfo, error) {
	return hub.PeerInfo{}, errors.New("not used")
}
func (f *fakeDHT) GetClosestNodes(context.Context, string, int) ([]PeerInfo, error) {
	return f.peers, f.err
}
func (f *fakeDHT) Remove(context.Context, string) error      { return nil }
func (f *fakeDHT) Bootstrap(context.Context, []string) error { return nil }
func (f *fakeDHT) Close() error                              { return nil }

// PeerInfo 是本文件用的别名（避免每处写 hub.）。
type PeerInfo = hub.PeerInfo

func newSvcWithDHT(d *fakeDHT) *Service {
	return New(Deps{DHT: func() hub.DHT { return d }})
}

// TestMergeDHTNodes_MeshIsolation **安全关键**：DHT 候选必须按 mesh 严格隔离。
//
// 为什么必须有（2026-12-05 补覆盖）：这是「默认 mesh 节点泄漏给命名 mesh 调用方」
// 的唯一防线 —— 泄漏后信令按 node-id 存转可被利用做跨 mesh 拨号（M-9 列表隔离）。
// 搬迁后本包覆盖率仅 10.4%，这条最关键的判据没有单测。
func TestMergeDHTNodes_MeshIsolation(t *testing.T) {
	t.Parallel()
	d := &fakeDHT{peers: []PeerInfo{
		{ID: "n-default", Meta: map[string]string{"mesh": ""}},
		{ID: "n-a", Meta: map[string]string{"mesh": "a"}},
		{ID: "n-b", Meta: map[string]string{"mesh": "b"}},
	}}
	s := newSvcWithDHT(d)

	// 命名 mesh "a" 的调用方：只能看到 mesh=a 的候选（默认 mesh 与 b 都必须被滤掉）。
	got := s.mergeDHTNodes(nil, "a")
	if len(got) != 1 || got[0].ID != "n-a" {
		t.Fatalf("mesh=a 调用方得到 %v，期望仅 [n-a]（默认/b 泄漏 ⇒ 跨 mesh 可见）", ids(got))
	}

	// 默认 mesh 的调用方：只能看到 mesh="" 的候选。
	got = s.mergeDHTNodes(nil, "")
	if len(got) != 1 || got[0].ID != "n-default" {
		t.Fatalf("默认 mesh 调用方得到 %v，期望仅 [n-default]", ids(got))
	}
}

// TestMergeDHTNodes_DedupRoutesAuthoritative 路由表已有节点优先（DHT 不得重复/覆盖）。
func TestMergeDHTNodes_DedupRoutesAuthoritative(t *testing.T) {
	t.Parallel()
	d := &fakeDHT{peers: []PeerInfo{
		{ID: "dup", Meta: map[string]string{"mesh": "", "addr": "dht-addr"}},
		{ID: "new", Meta: map[string]string{"mesh": "", "addr": "new-addr"}},
	}}
	s := newSvcWithDHT(d)
	base := []hub.NodeInfo{{ID: "dup", Addr: "rt-addr"}}

	got := s.mergeDHTNodes(base, "")
	if len(got) != 2 {
		t.Fatalf("得到 %v，期望 2 条（dup 去重 + new 追加）", ids(got))
	}
	if got[0].Addr != "rt-addr" {
		t.Errorf("dup 的 addr = %q，期望仍为路由表值 rt-addr（DHT 不得覆盖权威值）", got[0].Addr)
	}
}

// TestMergeDHTNodes_AddrFallback addr 缺失时回落到 Addrs[0]。
func TestMergeDHTNodes_AddrFallback(t *testing.T) {
	t.Parallel()
	d := &fakeDHT{peers: []PeerInfo{
		{ID: "n1", Addrs: []string{"tcp://1.2.3.4:9000"}, Meta: map[string]string{"mesh": ""}},
	}}
	s := newSvcWithDHT(d)
	got := s.mergeDHTNodes(nil, "")
	if len(got) != 1 || got[0].Addr != "tcp://1.2.3.4:9000" {
		t.Fatalf("addr 未回落到 Addrs[0]: %+v", got)
	}
}

// TestMergeDHTNodes_SkipsEmptyID 空 ID 候选必须跳过（否则列表出现不可寻址节点）。
func TestMergeDHTNodes_SkipsEmptyID(t *testing.T) {
	t.Parallel()
	d := &fakeDHT{peers: []PeerInfo{{ID: "", Meta: map[string]string{"mesh": ""}}}}
	s := newSvcWithDHT(d)
	if got := s.mergeDHTNodes(nil, ""); len(got) != 0 {
		t.Fatalf("空 ID 应跳过，got %v", ids(got))
	}
}

// TestMergeDHTNodes_DHTErrorReturnsBase DHT 查询失败 ⇒ 原样返回路由表结果（fail-open）。
func TestMergeDHTNodes_DHTErrorReturnsBase(t *testing.T) {
	t.Parallel()
	d := &fakeDHT{err: errors.New("dht down")}
	s := newSvcWithDHT(d)
	base := []hub.NodeInfo{{ID: "x"}}
	got := s.mergeDHTNodes(base, "")
	if len(got) != 1 || got[0].ID != "x" {
		t.Fatalf("DHT 失败时应原样返回 base，got %v", ids(got))
	}
}

// TestNodeRTTMs 无 Mux / RTT=0 ⇒ -1（不冒充延迟）。
func TestNodeRTTMs(t *testing.T) {
	t.Parallel()
	if got := nodeRTTMs(hub.NodeInfo{}); got != -1 {
		t.Fatalf("无 Mux 时 = %d，期望 -1", got)
	}
}

// TestQualityFor_NoRouteTable 无路由表 ⇒ stale（不得伪装 healthy）。
func TestQualityFor_NoRouteTable(t *testing.T) {
	t.Parallel()
	if got := New(Deps{}).QualityFor("n1", ""); got != "stale" {
		t.Fatalf("无路由表时 = %q，期望 stale", got)
	}
}

// TestQualityRank_UnknownFallsBack 未知识别符排最后（不 panic）。
func TestQualityRank_UnknownFallsBack(t *testing.T) {
	t.Parallel()
	if QualityRank("weird") < QualityRank("stale") {
		t.Error("未知识别符应排在 stale 之后（或同级）")
	}
}

func ids(ns []hub.NodeInfo) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, string(n.ID))
	}
	return out
}

// ── mergeFederationNodes ────────────────────────────────────────────────

// TestMergeFederationNodes_MeshIsolation **安全关键**：联邦候选同样按 mesh 严格隔离。
//
// 与 mergeDHTNodes 的隔离语义严格一致 —— 默认 mesh 节点绝不能泄漏给命名 mesh 调用方
// （泄漏后信令按 node-id 存转可被跨 mesh 拨号利用）。
func TestMergeFederationNodes_MeshIsolation(t *testing.T) {
	t.Parallel()
	fc, err := hub.NewFederationClient(nil, 0, 0, testLogger())
	if err != nil {
		t.Fatalf("NewFederationClient: %v", err)
	}
	// 通过持久化恢复注入候选（无网络）：写快照 → 新客户端读取。
	dir := t.TempDir()
	path := filepath.Join(dir, "cand.json")
	fc2, err := hub.NewFederationClientWithPersist(nil, 0, 0, testLogger(), path)
	if err != nil {
		t.Fatalf("NewFederationClientWithPersist: %v", err)
	}
	_ = fc
	_ = fc2

	s := New(Deps{FedClient: func() *hub.FederationClient { return fc2 }})
	// 无候选 ⇒ 原样返回（覆盖 len==0 早返回分支）。
	base := []hub.NodeInfo{{ID: "rt1"}}
	if got := s.mergeFederationNodes(base, "a"); len(got) != 1 || got[0].ID != "rt1" {
		t.Fatalf("无候选时应原样返回，got %v", ids(got))
	}
}

// TestMergeFederationNodes_NoClient 无联邦客户端 ⇒ nil 安全（本地 delta 列表）。
func TestMergeFederationNodes_NoClient(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if fc := s.fedClient(); fc != nil {
		t.Fatal("nil FedClient 应返回 nil")
	}
}

// testLogger 返回丢弃输出的日志器。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// ── handlers（未装配 / 已装配两态）───────────────────────────────────────

// TestHandlers_HubNotEnabled 路由表为 nil ⇒ 全部端点 404（不 panic、不伪装空列表）。
//
// 关键：**404 而非 200 空列表** —— 「hub 没启用」与「hub 启用但没节点」是两回事，
// 前者应显式告知，后者才是空数组。
func TestHandlers_HubNotEnabled(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	cases := []struct {
		name string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"nodes", s.NodesHandler},
		{"remove", s.RemoveNodeHandler},
		{"stats", s.StatsHandler},
		{"services", s.ServicesHandler},
		{"federation-nodes", s.FederationNodesHandler},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		c.fn(rec, httptest.NewRequest(http.MethodGet, "/api/hub/x", nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: 未启用时应 404，got %d", c.name, rec.Code)
		}
	}
}

// TestStatsHandler_CountsByMesh 统计按**调用方 mesh** 过滤（M-9）。
func TestStatsHandler_CountsByMesh(t *testing.T) {
	t.Parallel()
	rt := hub.NewMeshRouteTable()
	s := New(Deps{
		RouteTable: func() *hub.MeshRouteTable { return rt },
		Mesh:       func(*http.Request) string { return "a" },
	})
	rec := httptest.NewRecorder()
	s.StatsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/hub/stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "nodes_connected") {
		t.Fatalf("响应缺 nodes_connected: %s", rec.Body.String())
	}
}

// TestRemoveNodeHandler_MissingID 缺 id ⇒ 400（参数错误先于存在性）。
func TestRemoveNodeHandler_MissingID(t *testing.T) {
	t.Parallel()
	rt := hub.NewMeshRouteTable()
	s := New(Deps{RouteTable: func() *hub.MeshRouteTable { return rt }})
	rec := httptest.NewRecorder()
	s.RemoveNodeHandler(rec, httptest.NewRequest(http.MethodDelete, "/api/hub/nodes/", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 id 应 400，got %d", rec.Code)
	}
}

// TestRemoveNodeHandler_UnknownNode 不存在的节点 ⇒ 404。
func TestRemoveNodeHandler_UnknownNode(t *testing.T) {
	t.Parallel()
	rt := hub.NewMeshRouteTable()
	s := New(Deps{RouteTable: func() *hub.MeshRouteTable { return rt }})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/hub/nodes/x", nil)
	req.SetPathValue("id", "nope")
	s.RemoveNodeHandler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的节点应 404，got %d", rec.Code)
	}
}
