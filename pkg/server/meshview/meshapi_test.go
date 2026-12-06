// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meshview

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestEntriesForOwner_NilCfg 配置未就绪（nil）时返回空切片（不是 panic）。
func TestEntriesForOwner_NilCfg(t *testing.T) {
	t.Parallel()
	if got := EntriesForOwner(nil, "owner1"); len(got) != 0 {
		t.Fatalf("nil cfg 应返回空条目，got %d", len(got))
	}
}

// TestEntriesForOwner_NoACL 有卷但无 ACL 时不产出条目（空切片而非 nil）。
func TestEntriesForOwner_NoACL(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Volumes = append(cfg.Volumes, config.VolumeConfig{Name: "v1"})
	got := EntriesForOwner(cfg, "owner1")
	// 无 ACL 的卷不产出条目（本域语义：只列显式 mesh_readers 授权）。
	if len(got) != 0 {
		t.Fatalf("无 ACL 时应返回空条目，got %d", len(got))
	}
}

// TestEntriesForOwner_FiltersByOwner 只返回 owner **匹配**的条目（不匹配的必须过滤掉）。
//
// 这一条锁的是本域最核心的语义：mesh ACL 是**按 owner 授权**的视图，泄漏他人条目
// 等于越权可见。变异（把 owner 比较改成恒真）后本用例必红。
func TestEntriesForOwner_FiltersByOwner(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Volumes = append(cfg.Volumes, config.VolumeConfig{
		Name: "v1",
		ACL: &config.VolumeACLConfig{
			MeshReaders: []config.VolumeMeshReaderConfig{
				{Owner: "alice", Scope: "read"},
				{Owner: "bob", Scope: "read"},
			},
		},
	})
	got := EntriesForOwner(cfg, "alice")
	if len(got) != 1 {
		t.Fatalf("alice 应只看到 1 条，got %d", len(got))
	}
	if got[0].Volume != "v1" {
		t.Errorf("条目卷 = %q，期望 v1", got[0].Volume)
	}
}

// ── StatusView（配置态 + 运行态合成）─────────────────────────────────────

// TestStatusView_NilCfg 无配置 ⇒ 空状态（不 panic、不伪造启用）。
func TestStatusView_NilCfg(t *testing.T) {
	t.Parallel()
	st := New(Deps{}).StatusView()
	if st.RemoteRead != nil || st.RemoteWrite != nil || st.Node != nil {
		t.Fatalf("nil cfg 应返回空状态，got %+v", st)
	}
}

// TestStatusView_RuntimeOverridesConfig 运行态地址优先于配置（真的在监听哪个端口）。
func TestStatusView_RuntimeOverridesConfig(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.RemoteRead.Enabled = true
	cfg.RemoteRead.Listen = "127.0.0.1:1111"
	s := New(Deps{
		Cfg:         func() *config.Config { return cfg },
		RuntimeInfo: func() MeshRuntimeInfo { return MeshRuntimeInfo{RemoteReadAddr: "127.0.0.1:2222"} },
	})
	st := s.StatusView()
	if st.RemoteRead == nil || st.RemoteRead.Addr != "127.0.0.1:2222" {
		t.Fatalf("应优先运行态地址，got %+v", st.RemoteRead)
	}
}

// TestStatusView_FallsBackToConfigAddr 运行态为空 ⇒ 回落到配置的监听地址。
func TestStatusView_FallsBackToConfigAddr(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.RemoteWrite.Enabled = true
	cfg.RemoteWrite.Listen = "127.0.0.1:3333"
	st := New(Deps{Cfg: func() *config.Config { return cfg }}).StatusView()
	if st.RemoteWrite == nil || st.RemoteWrite.Addr != "127.0.0.1:3333" {
		t.Fatalf("应回落到配置地址，got %+v", st.RemoteWrite)
	}
}

// TestStatusView_DisabledFacesOmitted 未启用的面不得出现在视图里（不泄露"已配置但没启"）。
func TestStatusView_DisabledFacesOmitted(t *testing.T) {
	t.Parallel()
	st := New(Deps{Cfg: func() *config.Config { return &config.Config{} }}).StatusView()
	if st.RemoteRead != nil || st.RemoteWrite != nil {
		t.Fatalf("未启用的面不应出现，got read=%v write=%v", st.RemoteRead, st.RemoteWrite)
	}
}

// TestStatusView_NodeRunningFromRuntime node 角色的 Running 来自**运行态**（不是配置）。
//
// 关键区分：「配置了 node」≠「node 真的起来了」—— 视图必须反映后者。
func TestStatusView_NodeRunningFromRuntime(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Mesh.Node.Enabled = true
	s := New(Deps{
		Cfg:         func() *config.Config { return cfg },
		RuntimeInfo: func() MeshRuntimeInfo { return MeshRuntimeInfo{NodeRoleRunning: false} },
	})
	st := s.StatusView()
	if st.Node == nil {
		t.Fatal("已配置 node 时应有 Node 段")
	}
	if st.Node.Running {
		t.Error("运行态未起 ⇒ Running 必须为 false（不得按配置冒充）")
	}
}
