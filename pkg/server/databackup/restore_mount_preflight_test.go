// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateDarwinVolumesMountRejectsMissingVolume(t *testing.T) {
	t.Parallel()
	err := validateDarwinVolumesMount("cache:pool:0", "/Volumes/DefinitelyMissingSproxyVolumeXYZ/cache")
	if err == nil || !strings.Contains(err.Error(), "不存在/未挂载") {
		t.Fatalf("未挂载 /Volumes 目标应拒绝, got %v", err)
	}
	if err := validateDarwinVolumesMount("cache:pool:0", filepath.Join(t.TempDir(), "cache")); err != nil {
		t.Fatalf("非 /Volumes 目标不应被挂载检查拒绝: %v", err)
	}
}

func TestBuildRestorePlan_PreflightChecksVolumeMountAndSpace(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	manifest := Manifest{
		Format: Format, Profile: ProfileFull,
		Roots:   []RootSpec{{ID: "cache:pool:0", Kind: RootCache, OriginalPath: filepath.Join(base, "old-cache"), Exists: true}},
		Entries: []Entry{{Root: "cache:pool:0", Path: "vol/file.bin", Type: "file", Size: 1, SHA256: "aa"}},
	}
	if runtime.GOOS != "windows" {
		_, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
			TargetMap: map[string]string{"cache:pool:0": "/Volumes/DefinitelyMissingSproxyVolumeXYZ/cache"},
			TargetOS:  "darwin",
		})
		if err == nil || !strings.Contains(err.Error(), "/Volumes") {
			t.Fatalf("darwin /Volumes 未挂载应拒绝: %v", err)
		}
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 Unix 文件系统空间探测")
	}
	big := manifest
	big.Entries = []Entry{{Root: "cache:pool:0", Path: "vol/file.bin", Type: "file", Size: int64(1) << 60, SHA256: "aa"}}
	_, err := BuildRestorePlan("a.tar.gz", big, RestoreOptions{
		TargetMap: map[string]string{"cache:pool:0": filepath.Join(base, "new-cache")},
	})
	if err == nil || !strings.Contains(err.Error(), "剩余空间不足") {
		t.Fatalf("空间不足应拒绝, got %v", err)
	}
}
