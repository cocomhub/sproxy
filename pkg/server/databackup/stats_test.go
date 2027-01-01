// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import "testing"

func TestSummarizeManifest(t *testing.T) {
	t.Parallel()
	m := Manifest{Entries: []Entry{
		{Root: "storage", Path: "a", Type: EntryTypeFile, Size: 10},
		{Root: "storage", Path: "b", Type: EntryTypeFile, Size: 7},
		{Root: "storage", Path: "d", Type: EntryTypeDir},
		{Root: "storage", Path: "d/link", Type: EntryTypeSymlink, Target: "a"},
		{Root: "storage", Path: "d/hard", Type: EntryTypeHardlink, Target: "a"},
		{Root: "storage", Path: "d/zero", Type: EntryTypeFile, Size: 0},
	}}
	got := SummarizeManifest(m)
	want := ManifestStats{Entries: 6, Files: 3, Dirs: 1, Symlinks: 1, Hardlinks: 1, TotalBytes: 17}
	if got != want {
		t.Fatalf("SummarizeManifest=%+v want %+v", got, want)
	}
}
