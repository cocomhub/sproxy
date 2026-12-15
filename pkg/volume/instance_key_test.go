// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

import "testing"

func TestFindUniqueVolumeByName_OwnerScoped(t *testing.T) {
	t.Parallel()
	vols := []Volume{
		{Name: "main"},
		{Name: "same", Owner: "alice"},
		{Name: "same", Owner: "bob"},
	}
	if v, ok := FindUniqueVolumeByName(vols, "main"); !ok || v.Name != "main" {
		t.Fatalf("唯一全局卷应命中: ok=%v v=%+v", ok, v)
	}
	if _, ok := FindUniqueVolumeByName(vols, "same"); ok {
		t.Fatal("跨 owner 同名卷必须 fail-closed")
	}
	if !VolumeNameExists(vols, "same") {
		t.Fatal("同名卷存在性应为 true")
	}
	if VolumeNameExists(vols, "nope") {
		t.Fatal("不存在卷应为 false")
	}
	if got := VolumesByName(vols, "same"); len(got) != 2 || got[0].Owner != "alice" || got[1].Owner != "bob" {
		t.Fatalf("VolumesByName(same) = %+v", got)
	}
	if got := VolumesByName(vols, "nope"); len(got) != 0 {
		t.Fatalf("VolumesByName(nope) = %+v", got)
	}
}
