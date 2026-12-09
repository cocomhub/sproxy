// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import "testing"

func TestVolumeWalk_AllEntriesHits(t *testing.T) {
	t.Parallel()
	w := &volumeWalk{vol: "v", qLower: "abc", seen: map[string]bool{}}
	hits := w.allEntriesHits([]ExternalEntry{
		{Name: "abc.txt", Path: "dir/abc.txt", Size: 3, MTime: 7, Checksum: "sum"},
		{Name: "other.txt", Path: "dir/other.txt", Size: 4},
		{Name: "abc-dir", Path: "abc-dir", IsDir: true},
	})
	if len(hits.files) != 2 {
		t.Fatalf("hits = %+v，want 文件+目录 2 命中", hits.files)
	}
	if hits.files[0].Name != "dir/abc.txt" || hits.files[0].Size != 3 || hits.files[0].Volume != "v" || hits.files[0].Checksum != "sum" {
		t.Fatalf("文件命中字段错误: %+v", hits.files[0])
	}
	if !hits.files[1].IsDir || hits.files[1].Name != "abc-dir" {
		t.Fatalf("目录命中错误: %+v", hits.files[1])
	}
	if hits.truncated {
		t.Fatal("未超预算不得 truncated")
	}
}
