// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

// policy_test.go 钉住 `DefaultVolumeAllows` 的判据（2026-12-05 收敛为唯一实现）。
//
// 该判据此前在 `pkg/files` 与 `pkg/server` 各写一份、靠「函数体逐字一致」门禁同步；
// 现在只有这一处实现，故这里的用例就是**唯一判据来源**。

import "testing"

// fakeSet 是 VolumeSetLookup 的最小替身（Default + ByName）。
type fakeSet struct {
	def    Volume
	byName map[string]Volume
}

func (f fakeSet) Default() Volume                { return f.def }
func (f fakeSet) ByName(n string) (Volume, bool) { v, ok := f.byName[n]; return v, ok }

func TestDefaultVolumeAllows(t *testing.T) {
	t.Parallel()
	allowOwner := Volume{Name: "main", ACL: ACL{Mode: ModeAllow, Owners: map[string]struct{}{"alice": {}}}}
	denyAll := Volume{Name: "vault", ACL: ACL{Mode: ModeDeny, Owners: map[string]struct{}{"alice": {}}}}

	cases := []struct {
		name string
		set  VolumeSetLookup
		want bool
	}{
		{"未装配卷集合 ⇒ 恒放行（唯一根即默认）", nil, true},
		{"allow 名单命中", fakeSet{def: allowOwner, byName: map[string]Volume{"main": allowOwner}}, true},
		{"allow 名单未命中", fakeSet{def: allowOwner, byName: map[string]Volume{"main": allowOwner}}, false},
		{"deny 名单命中 ⇒ 拒绝", fakeSet{def: denyAll, byName: map[string]Volume{"vault": denyAll}}, false},
		{"默认卷名查不到 ⇒ 拒绝（fail-closed）", fakeSet{def: Volume{Name: "ghost"}}, false},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			owner := "alice"
			if i == 2 {
				owner = "bob"
			}
			if got := DefaultVolumeAllows(c.set, owner); got != c.want {
				t.Fatalf("DefaultVolumeAllows(owner=%s) = %v, want %v", owner, got, c.want)
			}
		})
	}
}
