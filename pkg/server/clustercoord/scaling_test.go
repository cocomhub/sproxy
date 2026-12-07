// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clustercoord

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"

	"github.com/cocomhub/sproxy/pkg/state"
)

// TestClusterConfig_Validate 验证集群段校验：NodeID 必填/Role 枚举/resync 非负。
func TestClusterConfig_Validate(t *testing.T) {
	t.Parallel()
	// 合法 master
	if err := (config.ClusterConfig{Enabled: true, NodeID: "n1", Role: "master"}).Validate(); err != nil {
		t.Fatalf("合法 master 应通过: %v", err)
	}
	// 合法 replica
	if err := (config.ClusterConfig{Enabled: true, NodeID: "r2", Role: "replica"}).Validate(); err != nil {
		t.Fatalf("合法 replica 应通过: %v", err)
	}
	// NodeID 空
	if err := (config.ClusterConfig{Enabled: true, Role: "master"}).Validate(); err == nil {
		t.Fatal("NodeID 空应拒绝")
	}
	// Role 非法
	if err := (config.ClusterConfig{Enabled: true, NodeID: "n1", Role: "bogus"}).Validate(); err == nil {
		t.Fatal("Role 非法应拒绝")
	}
	// resync 负
	if err := (config.ClusterConfig{Enabled: true, NodeID: "n1", Role: "master", ResyncInterval: -1}).Validate(); err == nil {
		t.Fatal("resync 负应拒绝")
	}
	// 未启用 → 任意配置通过（零回归）
	if err := (config.ClusterConfig{Enabled: false, Role: "bogus"}).Validate(); err != nil {
		t.Fatalf("未启用应通过: %v", err)
	}
}

// TestNodeRegistry_CASJoin 验证并发同 id 加入 → 恰一个成功。
func TestNodeRegistry_CASJoin(t *testing.T) {
	t.Parallel()
	st := state.NewLocalStateStore(t.TempDir(), slog.Default())
	r := NewNodeRegistry(st, slog.Default())
	if err := r.Join(context.Background(), "node-1", "replica"); err != nil {
		t.Fatalf("首次 Join: %v", err)
	}
	// 同 id 二次加入（CAS joining→active 已被占）→ 失败
	if err := r.Join(context.Background(), "node-1", "replica"); err == nil {
		t.Fatal("同 id 二次加入应失败（CAS 仲裁）")
	}
}

// TestNodeRegistry_Lifecycle 验证状态机 joining→active→draining→leaving。
func TestNodeRegistry_Lifecycle(t *testing.T) {
	t.Parallel()
	st := state.NewLocalStateStore(t.TempDir(), slog.Default())
	r := NewNodeRegistry(st, slog.Default())
	_ = r.Join(context.Background(), "node-1", "master")
	if err := r.SetStatus(context.Background(), "node-1", "draining"); err != nil {
		t.Fatalf("SetStatus draining: %v", err)
	}
	if err := r.SetStatus(context.Background(), "node-1", "leaving"); err != nil {
		t.Fatalf("SetStatus leaving: %v", err)
	}
	// 非法跳转（leaving → active）拒绝
	if err := r.SetStatus(context.Background(), "node-1", "active"); err == nil {
		t.Fatal("leaving → active 非法跳转应拒绝")
	}
}

// TestClusterNodesEndpoint 验证 /api/cluster/nodes：未装配 400 + 装配返回节点。
func TestClusterNodesEndpoint(t *testing.T) {
	t.Parallel()
	s := &Service{}
	// 未装配 → 400
	req := httptest.NewRequest(http.MethodGet, "/api/cluster/nodes", nil)
	rec := httptest.NewRecorder()
	s.HandleClusterNodes(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未装配 code = %d, want 400", rec.Code)
	}
	// 装配 → 200 + 节点
	st := state.NewLocalStateStore(t.TempDir(), slog.Default())
	s.nodeRegistry = NewNodeRegistry(st, slog.Default())
	_ = s.nodeRegistry.Join(context.Background(), "node-1", "master")
	req2 := httptest.NewRequest(http.MethodGet, "/api/cluster/nodes", nil)
	rec2 := httptest.NewRecorder()
	s.HandleClusterNodes(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("装配 code = %d, want 200", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), "node-1") || !strings.Contains(rec2.Body.String(), "master") {
		t.Fatalf("响应缺节点: %s", rec2.Body.String())
	}
}

// TestClusterSelfEndpoint 验证 /api/cluster/self：未启用 400 + 启用返回身份。
func TestClusterSelfEndpoint(t *testing.T) {
	t.Parallel()
	s := &Service{}
	req := httptest.NewRequest(http.MethodGet, "/api/cluster/self", nil)
	rec := httptest.NewRecorder()
	s.HandleClusterSelf(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未启用 code = %d, want 400", rec.Code)
	}
	// 启用 → cfgPtr 注入
	var cfgPtr atomic.Pointer[config.Config]
	cfg := config.Default()
	cfg.Cluster = config.ClusterConfig{Enabled: true, NodeID: "node-1", Role: "replica"}
	cfgPtr.Store(cfg)
	s.cfgPtr = &cfgPtr
	req2 := httptest.NewRequest(http.MethodGet, "/api/cluster/self", nil)
	rec2 := httptest.NewRecorder()
	s.HandleClusterSelf(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("启用 code = %d, want 200", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), "node-1") || !strings.Contains(rec2.Body.String(), "replica") {
		t.Fatalf("响应缺身份: %s", rec2.Body.String())
	}
}

// TestMarkNodeStatus 钉住**节点状态机的生产触发路径**（2026-12 接线审计）：
// 优雅关闭流程经 MarkNodeDraining / MarkNodeLeaving 驱动 SetStatus，此前该状态机
// 只被测试驱动 ⇒ 生产 status 恒为 active，draining/leaving 永远不可见。
func TestMarkNodeStatus(t *testing.T) {
	t.Parallel()

	// 未装配（单节点）⇒ no-op，不得 panic。
	(&Service{}).MarkNodeDraining(context.Background())
	(&Service{}).MarkNodeLeaving(context.Background())

	st := state.NewLocalStateStore(t.TempDir(), slog.Default())
	var cfgPtr atomic.Pointer[config.Config]
	cfg := config.Default()
	cfg.Cluster = config.ClusterConfig{Enabled: true, NodeID: "node-1", Role: "master"}
	cfgPtr.Store(cfg)
	s := &Service{nodeRegistry: NewNodeRegistry(st, slog.Default())}
	s.cfgPtr = &cfgPtr
	if err := s.nodeRegistry.Join(context.Background(), "node-1", "master"); err != nil {
		t.Fatalf("Join: %v", err)
	}

	s.MarkNodeDraining(context.Background())
	if got := nodeStatusOf(t, s, "node-1"); got != "draining" {
		t.Fatalf("MarkNodeDraining 后 status = %q, want draining", got)
	}
	s.MarkNodeLeaving(context.Background())
	if got := nodeStatusOf(t, s, "node-1"); got != "leaving" {
		t.Fatalf("MarkNodeLeaving 后 status = %q, want leaving", got)
	}
}

// nodeStatusOf 从注册表读回指定节点状态（测试辅助）。
func nodeStatusOf(t *testing.T, svc *Service, nodeID string) string {
	t.Helper()
	if e, ok := svc.nodeRegistry.List(context.Background())[nodeID]; ok {
		return e.Status
	}
	t.Fatalf("节点 %s 不在注册表", nodeID)
	return ""
}
