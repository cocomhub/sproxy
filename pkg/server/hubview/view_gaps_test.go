// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hubview

// view_gaps_test.go 补 hub 视图面的剩余分支（此前 `mergeFederationNodes` 20%、
// `nodeRTTMs` 33%、`RemoveNodeHandler` 55.6%、`ServicesHandler` 65.4%、`QualityFor` 80%）：
//
//   - `nodeRTTMs`：无 mux / 无采样 ⇒ **-1**（禁静默当 0 假报健康）；有采样 ⇒ 毫秒；
//   - `QualityFor` 全矩阵：未装配/未知/过期 ⇒ stale；有连接无 mux ⇒ **unknown**；
//     重传或错误计数 > 0 ⇒ degraded；否则 healthy；
//   - `mergeFederationNodes`：联邦候选按 mesh 严格隔离、按 node-id 去重（路由表优先）、
//     跳过空 id；
//   - `FederationNodesHandler` 合并联邦候选（跨 mesh 不可见）；
//   - `ServicesHandler` 合并联邦候选服务（跨 mesh 过滤、已存在 (node,name) 去重、质量排序）；
//   - `RemoveNodeHandler` 成功路径 + 同步从 DHT 移除（DHT 失败仍 200 且节点已从路由表移除）。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// newTestMux 起一条内存 mux 连接（Provider 关闭由 cleanup 收）。
func newTestMux(t *testing.T) *mux.Mux {
	t.Helper()
	a, _ := xfertest.Pipe()
	m := mux.New(a, mux.RoleDialer)
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// TestNodeRTTMs_Branches：无 mux / 无采样 ⇒ -1；有采样 ⇒ 纳秒换算毫秒。
func TestNodeRTTMs_Branches(t *testing.T) {
	t.Parallel()
	if got := nodeRTTMs(hub.NodeInfo{ID: "no-mux"}); got != -1 {
		t.Fatalf("无 mux 应返回 -1（未知），got %d", got)
	}
	m := newTestMux(t)
	n := hub.NodeInfo{ID: "with-mux", Mux: m}
	if got := nodeRTTMs(n); got != -1 {
		t.Fatalf("未采样应返回 -1，got %d", got)
	}
	m.Metrics().LastRTTNanos.Store((15 * time.Millisecond).Nanoseconds())
	if got := nodeRTTMs(n); got != 15 {
		t.Fatalf("已采样应返回 15ms，got %d", got)
	}
}

// TestQualityFor_FullMatrix：质量分档全矩阵（stale / unknown / degraded / healthy）。
func TestQualityFor_FullMatrix(t *testing.T) {
	t.Parallel()
	// 未装配路由表 ⇒ stale（不是 healthy）。
	if got := New(Deps{}).QualityFor("x", ""); got != "stale" {
		t.Fatalf("未装配路由表应 stale，got %q", got)
	}
	rt := hub.NewMeshRouteTable()
	s := New(Deps{RouteTable: func() *hub.MeshRouteTable { return rt }})

	if got := s.QualityFor("ghost", ""); got != "stale" {
		t.Fatalf("未知节点应 stale，got %q", got)
	}
	// 连接超过 staleThreshold ⇒ stale（即使有 mux）。
	rt.Add("", hub.NodeInfo{ID: "old", Connected: time.Now().Add(-2 * staleThreshold), Mux: newTestMux(t)}, nil)
	if got := s.QualityFor("old", ""); got != "stale" {
		t.Fatalf("过期连接应 stale，got %q", got)
	}
	// 新鲜但无 mux ⇒ unknown（无观测面，不得伪造健康结论）。
	rt.Add("", hub.NodeInfo{ID: "nomux", Connected: time.Now()}, nil)
	if got := s.QualityFor("nomux", ""); got != "unknown" {
		t.Fatalf("无 mux 应 unknown，got %q", got)
	}
	// 重传 > 0 ⇒ degraded。
	mRet := newTestMux(t)
	mRet.Metrics().Retransmits.Add(1)
	rt.Add("", hub.NodeInfo{ID: "retrans", Connected: time.Now(), Mux: mRet}, nil)
	if got := s.QualityFor("retrans", ""); got != "degraded" {
		t.Fatalf("有重传应 degraded，got %q", got)
	}
	// 错误 > 0 ⇒ degraded。
	mErr := newTestMux(t)
	mErr.Metrics().Errors.Add(1)
	rt.Add("", hub.NodeInfo{ID: "errored", Connected: time.Now(), Mux: mErr}, nil)
	if got := s.QualityFor("errored", ""); got != "degraded" {
		t.Fatalf("有错误应 degraded，got %q", got)
	}
	// 新鲜 + mux + 无重传/错误 ⇒ healthy。
	rt.Add("", hub.NodeInfo{ID: "ok", Connected: time.Now(), Mux: newTestMux(t)}, nil)
	if got := s.QualityFor("ok", ""); got != "healthy" {
		t.Fatalf("正常应 healthy，got %q", got)
	}
}

// newFedClientWithCandidates 构造带注入候选节点的 FederationClient（无网络）。
func newFedClientWithCandidates(t *testing.T, cands map[string][]hub.FederationNode) *hub.FederationClient {
	t.Helper()
	fc, err := hub.NewFederationClient(nil, time.Minute, time.Second, testLogger())
	if err != nil {
		t.Fatalf("NewFederationClient: %v", err)
	}
	t.Cleanup(fc.Close)
	fc.SetCandidatesForTest(cands)
	return fc
}

// TestMergeFederationNodes_MeshDedupAndDefaultMesh：联邦候选按 mesh 严格隔离、去重、跳过空 id。
//
// **安全关键**：默认 mesh 节点不得泄漏给命名 mesh 调用方（否则跨 mesh 拨号可利用）。
func TestMergeFederationNodes_MeshDedupAndDefaultMesh(t *testing.T) {
	t.Parallel()
	fc := newFedClientWithCandidates(t, map[string][]hub.FederationNode{
		"hubA": {
			{ID: "n1", Mesh: "m1", Addr: "10.0.0.1"},
			{ID: "n2", Mesh: "m2", Addr: "10.0.0.2"},
			{ID: "", Mesh: "m1", Addr: "10.0.0.3"},
		},
		"hubB": {
			{ID: "n1", Mesh: "m1", Addr: "10.0.0.1"}, // 跨 peer 重复
			{ID: "n3", Mesh: "", Addr: "10.0.0.4"},   // 默认 mesh
		},
	})
	s := New(Deps{FedClient: func() *hub.FederationClient { return fc }})
	base := []hub.NodeInfo{{ID: "rt", Addr: "127.0.0.1"}}

	// 命名 mesh "m1"：只有 m1 的 n1 被并入（n2=m2、n3=默认 mesh 都被滤掉；空 id 跳过；n1 跨 peer 去重）。
	got := s.mergeFederationNodes(base, "m1")
	if len(got) != 2 || got[0].ID != "rt" || got[1].ID != "n1" || got[1].Addr != "10.0.0.1" {
		t.Fatalf("m1 合并结果不符: %v", ids(got))
	}
	// 默认 mesh ""：只并入默认 mesh 的 n3（命名 mesh 的候选不泄漏）。
	got = s.mergeFederationNodes(nil, "")
	if len(got) != 1 || got[0].ID != "n3" || got[0].Addr != "10.0.0.4" {
		t.Fatalf("默认 mesh 合并结果不符: %v", ids(got))
	}
	// 路由表优先：已有同名节点保留路由表地址、不再追加。
	got = s.mergeFederationNodes([]hub.NodeInfo{{ID: "n1", Addr: "rt-addr"}}, "m1")
	if len(got) != 1 || got[0].Addr != "rt-addr" {
		t.Fatalf("路由表节点应优先且不追加重复: %v", got)
	}
}

// TestFederationNodesHandler_MergesCandidates：已装配联邦客户端时端点合并候选（按 mesh 过滤）。
func TestFederationNodesHandler_MergesCandidates(t *testing.T) {
	t.Parallel()
	fc := newFedClientWithCandidates(t, map[string][]hub.FederationNode{
		"hubA": {{ID: "fed-a", Mesh: "m1", Addr: "10.0.0.9"}, {ID: "fed-b", Mesh: "m2", Addr: "10.0.0.10"}},
	})
	rt := hub.NewMeshRouteTable()
	rt.Add("m1", hub.NodeInfo{ID: "local-a"}, nil)
	s := New(Deps{
		RouteTable: func() *hub.MeshRouteTable { return rt },
		FedClient:  func() *hub.FederationClient { return fc },
		Mesh:       func(*http.Request) string { return "m1" },
	})
	rec := httptest.NewRecorder()
	s.FederationNodesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/hub/federation/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，body=%s", rec.Code, rec.Body.String())
	}
	var got []struct {
		ID   string `json:"id"`
		Mesh string `json:"mesh"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析: %v (%s)", err, rec.Body.String())
	}
	if len(got) != 2 {
		t.Fatalf("应含本地 local-a + 联邦 fed-a（fed-b 属 m2 被滤），got %+v", got)
	}
	seen := map[string]bool{}
	for _, n := range got {
		seen[n.ID] = true
	}
	if !seen["local-a"] || !seen["fed-a"] || seen["fed-b"] {
		t.Fatalf("合并结果不符: %+v", got)
	}
}

// TestServicesHandler_FederationMergeSortAndDedup：联邦候选服务跨 mesh 过滤、去重、按质量排序。
func TestServicesHandler_FederationMergeSortAndDedup(t *testing.T) {
	t.Parallel()
	rt := hub.NewMeshRouteTable()
	// 本地健康节点 local-a 宣告 files 服务。
	rt.Add("m1", hub.NodeInfo{ID: "local-a", Connected: time.Now(), Mux: newTestMux(t)},
		[]hub.Service{{Name: "files", Addr: "127.0.0.1:1001"}})
	// 本地另一个同质量节点 local-b（用于同档按 node 名稳定排序）。
	rt.Add("m1", hub.NodeInfo{ID: "local-b", Connected: time.Now(), Mux: newTestMux(t)},
		[]hub.Service{{Name: "tunnel", Addr: "127.0.0.1:1002"}})

	fc := newFedClientWithCandidates(t, nil)
	fc.SetCandidateServices("hubA", []hub.FederationService{
		{Node: "remote-a", Name: "files", Addr: "10.9.9.9:1", Mesh: "m1"},  // 并入，quality=stale
		{Node: "remote-b", Name: "files", Addr: "10.9.9.10:1", Mesh: "m2"}, // 跨 mesh 过滤
		{Node: "local-a", Name: "files", Addr: "dup", Mesh: "m1"},          // 与本地 (node,name) 重复 ⇒ 跳过
	})
	s := New(Deps{
		RouteTable: func() *hub.MeshRouteTable { return rt },
		FedClient:  func() *hub.FederationClient { return fc },
		Mesh:       func(*http.Request) string { return "m1" },
	})
	rec := httptest.NewRecorder()
	s.ServicesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/hub/services", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，body=%s", rec.Code, rec.Body.String())
	}
	var got []struct {
		Name    string `json:"name"`
		Node    string `json:"node"`
		Addr    string `json:"addr"`
		Quality string `json:"quality"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析: %v (%s)", err, rec.Body.String())
	}
	// 期望顺序：healthy(local-a, local-b 按 node 名) 在前，stale(remote-a) 在后。
	want := []struct{ node, name, quality string }{
		{"local-a", "files", "healthy"},
		{"local-b", "tunnel", "healthy"},
		{"remote-a", "files", "stale"},
	}
	if len(got) != len(want) {
		t.Fatalf("服务条数 = %d，want %d（%+v）", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Node != w.node || got[i].Name != w.name || got[i].Quality != w.quality {
			t.Fatalf("第 %d 条 = %+v，want %+v（顺序或质量不符）", i, got[i], w)
		}
	}
	if got[2].Addr != "10.9.9.9:1" {
		t.Fatalf("联邦候选 addr 应透传，got %q", got[2].Addr)
	}
}

// recordingDHT 记录 Remove 调用并可控返回错误（覆盖 RemoveNodeHandler 的 DHT 分支）。
type recordingDHT struct {
	removed []string
	err     error
}

func (d *recordingDHT) Register(context.Context, hub.PeerInfo) error { return nil }
func (d *recordingDHT) Lookup(context.Context, string) (hub.PeerInfo, error) {
	return hub.PeerInfo{}, errors.New("not used")
}
func (d *recordingDHT) GetClosestNodes(context.Context, string, int) ([]hub.PeerInfo, error) {
	return nil, nil
}
func (d *recordingDHT) Remove(_ context.Context, id string) error {
	d.removed = append(d.removed, id)
	return d.err
}
func (d *recordingDHT) Bootstrap(context.Context, []string) error { return nil }
func (d *recordingDHT) Close() error                              { return nil }

// TestRemoveNodeHandler_RemovesFromRouteTableAndDHT：成功路径踢出节点并从 DHT 同步移除；
// DHT 移除失败不得改变 200（路由表已移除，DHT 只是发现面）。
func TestRemoveNodeHandler_RemovesFromRouteTableAndDHT(t *testing.T) {
	t.Parallel()
	rt := hub.NewMeshRouteTable()
	rt.Add("", hub.NodeInfo{ID: "n-rm", Secret: "s1"}, nil)
	rt.Add("", hub.NodeInfo{ID: "n-rm2", Secret: "s2"}, nil)
	d := &recordingDHT{}
	s := New(Deps{
		RouteTable: func() *hub.MeshRouteTable { return rt },
		DHT:        func() hub.DHT { return d },
		Logger:     testLogger(),
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/hub/nodes/n-rm", nil)
	req.SetPathValue("id", "n-rm")
	s.RemoveNodeHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("成功移除应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"removed"`) || !strings.Contains(rec.Body.String(), `"node":"n-rm"`) {
		t.Fatalf("响应体不符: %s", rec.Body.String())
	}
	if rt.Has("n-rm") {
		t.Fatal("被踢节点必须从路由表移除")
	}
	if len(d.removed) != 1 || d.removed[0] != "n-rm" {
		t.Fatalf("应同步从 DHT 移除该节点: %v", d.removed)
	}

	// DHT 移除失败：仍 200（发现面失败不阻塞管理踢出），路由表已移除。
	d.err = errors.New("dht down")
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/hub/nodes/n-rm2", nil)
	req.SetPathValue("id", "n-rm2")
	s.RemoveNodeHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DHT 失败仍应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if rt.Has("n-rm2") {
		t.Fatal("被踢节点必须已从路由表移除（DHT 失败不影响）")
	}
	if len(d.removed) != 2 {
		t.Fatalf("DHT 移除应被调用两次: %v", d.removed)
	}
}
