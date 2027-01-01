// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"path/filepath"
	"strings"
	"testing"
)

func testManifestForOS(entries ...Entry) Manifest {
	return Manifest{
		Format:  Format,
		Profile: ProfileFull,
		Roots:   []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: "/old", LayoutVer: "2", Exists: true}},
		Entries: entries,
	}
}

func TestBuildRestorePlan_TargetOSDarwinValidation(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	targets := map[string]string{"storage": filepath.Join(base, "new")}
	cases := []struct {
		name    string
		entries []Entry
		want    string
	}{
		{
			name: "case collision",
			entries: []Entry{
				{Root: "storage", Path: "owner/user/A.txt", Type: "file", Size: 1, SHA256: "aa"},
				{Root: "storage", Path: "owner/user/a.txt", Type: "file", Size: 1, SHA256: "bb"},
			},
			want: "大小写冲突",
		},
		{
			name: "unicode nfc nfd collision",
			entries: []Entry{
				{Root: "storage", Path: "owner/caf\u00e9.txt", Type: "file", Size: 1, SHA256: "aa"},
				{Root: "storage", Path: "owner/cafe\u0301.txt", Type: "file", Size: 1, SHA256: "bb"},
			},
			want: "Unicode 归一化冲突",
		},
		{
			name: "path too long",
			entries: []Entry{
				{Root: "storage", Path: strings.Repeat("a/", 600) + "x.txt", Type: "file", Size: 1, SHA256: "aa"},
			},
			want: "路径总长度",
		},
		{
			name: "segment too long",
			entries: []Entry{
				{Root: "storage", Path: strings.Repeat("a", 256), Type: "file", Size: 1, SHA256: "aa"},
			},
			want: "路径段",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := BuildRestorePlan("a.tar.gz", testManifestForOS(tc.entries...), RestoreOptions{
				TargetMap: targets, TargetOS: "darwin",
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应报错含 %q，got %v", tc.want, err)
			}
		})
	}
	if _, err := BuildRestorePlan("a.tar.gz", testManifestForOS(Entry{Root: "storage", Path: "a.txt", Type: "file", Size: 1, SHA256: "aa"}), RestoreOptions{
		TargetMap: targets, TargetOS: "plan9",
	}); err == nil || !strings.Contains(err.Error(), "不支持的 --target-os") {
		t.Fatalf("非法 target-os 应拒绝, got %v", err)
	}
}

func TestBuildRestorePlan_DarwinSpecialModeWarning(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	plan, err := BuildRestorePlan("a.tar.gz", testManifestForOS(
		Entry{Root: "storage", Path: "owner/suid.bin", Type: "file", Size: 1, Mode: 0o4755, SHA256: "aa"},
	), RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(base, "new")}, TargetOS: "darwin",
	})
	if err != nil {
		t.Fatalf("BuildRestorePlan: %v", err)
	}
	if plan.TargetOS != "darwin" {
		t.Fatalf("plan.TargetOS=%q", plan.TargetOS)
	}
	if joined := strings.Join(plan.Warnings, "\n"); !strings.Contains(joined, "setuid/setgid") {
		t.Fatalf("应输出 macOS setuid/setgid 告警: %v", plan.Warnings)
	}
}
