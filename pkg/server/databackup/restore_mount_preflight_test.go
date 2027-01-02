// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"os"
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
	big := manifest
	big.Entries = []Entry{{Root: "cache:pool:0", Path: "vol/file.bin", Type: "file", Size: int64(1) << 60, SHA256: "aa"}}
	_, err := BuildRestorePlan("a.tar.gz", big, RestoreOptions{
		TargetMap: map[string]string{"cache:pool:0": filepath.Join(base, "new-cache")},
	})
	if err == nil || !strings.Contains(err.Error(), "剩余空间不足") {
		t.Fatalf("空间不足应拒绝, got %v", err)
	}
}

func TestDiskFreeBytes_PositiveAndKnown(t *testing.T) {
	t.Parallel()
	free, known, err := diskFreeBytes(t.TempDir())
	if err != nil {
		t.Fatalf("diskFreeBytes: %v", err)
	}
	if !known || free == 0 {
		t.Fatalf("available free bytes should be known and >0: known=%v free=%d", known, free)
	}
}

func TestDiskFreeBytes_NonExistentPathErrors(t *testing.T) {
	t.Parallel()
	_, _, err := diskFreeBytes(filepath.Join(t.TempDir(), "no-such-dir"))
	if err == nil {
		t.Fatal("不存在的目录应返回错误")
	}
}

func TestBuildRestorePlan_PreflightRejectsUnwritableParent(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("需要 POSIX 非 root 权限检查")
	}
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	manifest := Manifest{
		Format: Format, Profile: ProfileFull,
		Roots:   []RootSpec{{ID: "storage", Kind: RootStorage, OriginalPath: filepath.Join(base, "old"), Exists: true}},
		Entries: []Entry{{Root: "storage", Path: "a.txt", Type: "file", Size: 1, SHA256: "aa"}},
	}
	_, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		TargetMap: map[string]string{"storage": filepath.Join(locked, "storage")},
	})
	if err == nil || !strings.Contains(err.Error(), "不可写") {
		t.Fatalf("只读父目录应在 plan 阶段拒绝, got %v", err)
	}
}

func TestBuildRestorePlan_PreflightRejectsUnwritableConfigOutputParent(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("需要 POSIX 非 root 权限检查")
	}
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	manifest := Manifest{
		Format: Format, Profile: ProfileConfig,
		Config: &ConfigRecord{OriginalPath: filepath.Join(base, "old.yaml"), ArchivePath: "config/sproxy.yaml", Size: 1, SHA256: "aa"},
	}
	_, err := BuildRestorePlan("a.tar.gz", manifest, RestoreOptions{
		ConfigOut: filepath.Join(locked, "sproxy.yaml"),
	})
	if err == nil || !strings.Contains(err.Error(), "不可写") {
		t.Fatalf("只读父目录下的配置输出应在 plan 阶段拒绝, got %v", err)
	}
}

func TestBuildRestorePlan_RejectsAuxPathCollisions(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	archive := filepath.Join(base, "a.tar.gz")
	cfgOut := filepath.Join(base, "sproxy.yaml")
	manifest := Manifest{
		Format: Format, Profile: ProfileConfig,
		Config: &ConfigRecord{OriginalPath: filepath.Join(base, "old.yaml"), ArchivePath: "config/sproxy.yaml", Size: 1, SHA256: "aa"},
	}
	if _, err := BuildRestorePlan(archive, manifest, RestoreOptions{ConfigOut: archive}); err == nil || !strings.Contains(err.Error(), "不能使用同一路径") {
		t.Fatalf("config-out 与归档同路径应拒绝, got %v", err)
	}
	portable := manifest
	portable.PathBaseDir = filepath.Join(base, "oldbase")
	portable.PathVariables = map[string]string{"BASE_DIR": filepath.Join(base, "oldbase")}
	if _, err := BuildRestorePlan(archive, portable, RestoreOptions{
		ConfigOut: cfgOut, PortableConfig: true, PathsOut: cfgOut, TargetBase: filepath.Join(base, "newbase"),
	}); err == nil || !strings.Contains(err.Error(), "不能使用同一路径") {
		t.Fatalf("paths-out 与 config-out 同路径应拒绝, got %v", err)
	}
	journal := filepath.Join(base, "journal.json")
	if _, err := BuildRestorePlan(archive, portable, RestoreOptions{
		ConfigOut: cfgOut, PortableConfig: true, PathsOut: journal, JournalPath: journal, TargetBase: filepath.Join(base, "newbase"),
	}); err == nil || !strings.Contains(err.Error(), "不能使用同一路径") {
		t.Fatalf("paths-out 与 journal 同路径应拒绝, got %v", err)
	}
}
