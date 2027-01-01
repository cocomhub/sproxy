// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestFederatedUserQuota_ResolvesOwnerScopedUserVolumes 锁定用户卷配额解析必须带 owner：
// 不同 owner 的同名用户卷（alice/vault、bob/vault）各自独立；旧实现 QuotaLayer 只按 name
// 且固定 QuotaVolumeFor("", name) ⇒ 用户卷查不到配额层，GET /api/quota 恒 Partial 且用量漏记。
func TestFederatedUserQuota_ResolvesOwnerScopedUserVolumes(t *testing.T) {
	t.Parallel()
	vs := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = vs.Close() })
	scopes := map[string]*quota.Scope{}
	for _, owner := range []string{"alice", "bob"} {
		sc := quota.NewPool(1<<20).Scope("/tenant/"+owner, 1<<20)
		scopes[owner] = sc
		be := capacity.WrapStorageVolume(
			"vault",
			bareBE{fs: syncpkg.NewLocalFS(t.TempDir(), nil)},
			func(who string) *quota.Scope {
				if who == owner {
					return sc
				}
				return nil
			},
			quota.NewPool(1<<20), 1<<20, 0,
		)
		acl := volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}
		if err := vs.AddExternalVolume(volume.Volume{Name: "vault", Owner: owner, ACL: acl}, be); err != nil {
			t.Fatalf("AddExternalVolume(%s): %v", owner, err)
		}
	}
	scopes["alice"].Adjust(0, 100)
	scopes["bob"].Adjust(0, 900)
	h := NewQuotaView(QuotaViewDeps{
		Volumes:    func() *registry.Set { return vs },
		QuotaLayer: func(owner, name string) *registry.QuotaVolume { return vs.QuotaVolumeFor(owner, name) },
	})
	for _, tc := range []struct {
		owner string
		want  int64
	}{{"alice", 100}, {"bob", 900}} {
		got := h.FederatedUserQuota(tc.owner)
		if got.Partial {
			t.Fatalf("%s: 同名用户卷应有每用户权威，Partial 必须 false（vols=%+v）", tc.owner, got.Volumes)
		}
		if got.Used != tc.want {
			t.Fatalf("%s: Used=%d want %d（不得跨 owner 串账/漏账）", tc.owner, got.Used, tc.want)
		}
		if len(got.Volumes) != 1 || !got.Volumes[0].HasQuota {
			t.Fatalf("%s: 应返回 1 个有配额权威的用户卷视图，got %+v", tc.owner, got.Volumes)
		}
	}
}
