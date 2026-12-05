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
