// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestMoveProbeMetaQuota_UsesOwnerScopedPool 锁定跨卷移动的卷池配额按 (owner,卷名) 解析：
// 不同 owner 同名用户卷并存时，name-only Set.Pool("vault") 因重名歧义返回 nil ⇒ 配额探测
// 静默跳过（虚假成功）；必须走 PoolFor(owner,卷名) 才能看到目标卷真实已满。
func TestMoveProbeMetaQuota_UsesOwnerScopedPool(t *testing.T) {
	t.Parallel()
	alice := volume.Volume{Name: "vault", Owner: "alice"}
	bob := volume.Volume{Name: "vault", Owner: "bob"}
	full := quota.NewPool(1) // 任何 >0 预留都失败
	set := registry.NewSet([]volume.Volume{alice, bob}, nil, nil, map[string]*quota.Pool{
		volume.VolumeInstanceKey("alice", "vault"): full,
	}, "vault")
	t.Cleanup(func() { _ = set.Close() })
	h := &Handlers{volSet: set}
	status, resp, ok := h.moveProbeMetaQuota("alice", "f.bin", "vault", 1<<20)
	if ok {
		t.Fatalf("alice/vault 卷池已满时 meta 配额探测必须失败（旧实现 name-only Pool 歧义返回 nil 跳过）")
	}
	if status != 507 || resp.Success {
		t.Fatalf("状态=%d resp=%+v，want 507/失败", status, resp)
	}
}
