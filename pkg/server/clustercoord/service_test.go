// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clustercoord

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/state"
)

// --- Service 装配面（判据 16：写了访问器 ≠ 用了访问器）---

// TestService_SetAccessorsTakeEffect 锁定三个 Set* 注入**真的生效**。
//
// 为什么必须测：Set* 是最容易被「写了但没接到使用点」的形态 ——
// 注入成功但 markNodeStatus 仍读旧字段，测试不红、生产静默不生效。
func TestService_SetAccessorsTakeEffect(t *testing.T) {
	t.Parallel()
	st := state.NewLocalStateStore(t.TempDir(), slog.Default())
	reg := NewNodeRegistry(st, slog.Default())
	var cfgPtr atomic.Pointer[config.Config]
	cfg := config.Default()
	cfg.Cluster = config.ClusterConfig{Enabled: true, NodeID: "n1", Role: "master"}
	cfgPtr.Store(cfg)

	s := &Service{}
	s.SetNodeRegistry(reg)
	s.SetConfig(&cfgPtr)
	s.SetLogger(slog.Default())

	if s.nodeRegistry != reg {
		t.Fatal("SetNodeRegistry 未生效")
	}
	if s.cfgPtr != &cfgPtr {
		t.Fatal("SetConfig 未生效")
	}
	if s.logger == nil {
		t.Fatal("SetLogger 未生效")
	}

	// 行为面验证：注入后 MarkNodeStatus 必须真的写到注册表。
	if err := reg.Join(context.Background(), "n1", "master"); err != nil {
		t.Fatalf("Join: %v", err)
	}
	s.MarkNodeStatus(context.Background(), "draining")
	e, err := reg.Get(context.Background(), "n1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if e.Status != "draining" {
		t.Fatalf("状态 = %q, want draining（Set* 注入未接到使用点）", e.Status)
	}
}

// TestService_SetAccessorsNilSafe 锁定零值 Service 上的 Set* 不 panic。
func TestService_SetAccessorsNilSafe(t *testing.T) {
	t.Parallel()
	var s *Service
	s.SetNodeRegistry(nil)
	s.SetConfig(nil)
	s.SetLogger(nil)
	// 零值（非 nil 指针）也不得 panic。
	z := &Service{}
	z.SetNodeRegistry(nil)
	z.SetConfig(nil)
	z.SetLogger(nil)
}

// TestService_MarkNodeStatus_GuardsNoop 锁定未装配/未启用时的 no-op（单节点零回归）。
//
// 判据：集群未启用是**常态**（单节点部署），任何一处 panic 都会让关闭流程崩。
func TestService_MarkNodeStatus_GuardsNoop(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		s    *Service
	}{
		{"nil Service", nil},
		{"零值 Service", &Service{}},
		{"无注册表", &Service{cfgPtr: newCfgPtr(false, "")}},
		{"集群未启用", &Service{nodeRegistry: NewNodeRegistry(state.NewLocalStateStore(t.TempDir(), slog.Default()), slog.Default()), cfgPtr: newCfgPtr(false, "n1")}},
		{"NodeID 空", &Service{nodeRegistry: NewNodeRegistry(state.NewLocalStateStore(t.TempDir(), slog.Default()), slog.Default()), cfgPtr: newCfgPtr(true, "")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 全部必须静默 no-op（不 panic、不报错、不写状态）。
			c.s.MarkNodeStatus(context.Background(), "draining")
			c.s.MarkNodeDraining(context.Background())
			c.s.MarkNodeLeaving(context.Background())
		})
	}
}

// newCfgPtr 构造给定集群开关的配置指针。
func newCfgPtr(enabled bool, nodeID string) *atomic.Pointer[config.Config] {
	var p atomic.Pointer[config.Config]
	c := config.Default()
	c.Cluster = config.ClusterConfig{Enabled: enabled, NodeID: nodeID, Role: "master"}
	p.Store(c)
	return &p
}

// --- NodeRegistry.Get ---

// TestNodeRegistry_Get 锁定单节点读取：存在返回条目，不存在返回错误。
func TestNodeRegistry_Get(t *testing.T) {
	t.Parallel()
	st := state.NewLocalStateStore(t.TempDir(), slog.Default())
	r := NewNodeRegistry(st, slog.Default())
	if _, err := r.Get(context.Background(), "absent"); err == nil {
		t.Fatal("不存在的节点必须报错（不能返回零值伪装存在）")
	}
	if err := r.Join(context.Background(), "n1", "master"); err != nil {
		t.Fatalf("Join: %v", err)
	}
	e, err := r.Get(context.Background(), "n1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if e.Role != "master" {
		t.Fatalf("Role = %q, want master", e.Role)
	}
	if e.Status != "joining" && e.Status != "active" {
		t.Fatalf("Status = %q, want joining/active", e.Status)
	}
}
