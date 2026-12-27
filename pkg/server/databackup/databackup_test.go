// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume"
)

func TestBuildPlan_RootGraphAndOutputConflict(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storageRoot := filepath.Join(base, "data")
	if err := os.MkdirAll(storageRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(storageRoot, "nested-vol")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside-vol")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(base, "cache-disk")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StorageRoot: storageRoot,
		Volumes: []config.VolumeConfig{
			{Name: "main", Root: storageRoot},
			{Name: "nested", Root: nested},
			{Name: "outside", Root: outside},
			{Name: "remote", Type: "baidupcs", Extra: map[string]any{"bduss": "fake"}},
		},
		CachePools: []config.CachePoolConfig{{Name: "pool", Storages: []config.CacheStorageConfig{{Path: cacheDir}}}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	byID := map[string]RootSpec{}
	for _, r := range plan.Roots {
		byID[r.ID] = r
	}
	if r := byID["storage"]; r.CoveredBy != "" || !r.Exists {
		t.Fatalf("storage root 应为物理根: %+v", r)
	}
	if r := byID["volume:nested"]; r.CoveredBy != "storage" || r.RelativePath != "nested-vol" {
		t.Fatalf("嵌套静态卷应由 storage 覆盖: %+v", r)
	}
	if r := byID["volume:outside"]; r.CoveredBy != "" || !r.Exists {
		t.Fatalf("外部卷根应为物理根: %+v", r)
	}
	if r := byID["cache:pool:0"]; r.CoveredBy != "" || r.Kind != RootCache {
		t.Fatalf("cache root 应识别: %+v", r)
	}
	if err := plan.CheckOutputPath(filepath.Join(storageRoot, "backup.tar.gz")); err == nil {
		t.Fatal("输出在 storage_root 内应拒绝")
	}
	if err := plan.CheckOutputPath(filepath.Join(base, "backups", "b.tar.gz")); err != nil {
		t.Fatalf("root 外输出应允许: %v", err)
	}
	foundRemote := false
	for _, d := range plan.ExternalDependencies {
		if d.Type == "remote_volume" && d.Name == "remote" {
			foundRemote = true
		}
	}
	if !foundRemote {
		t.Fatalf("外部卷应进入 external_dependencies: %+v", plan.ExternalDependencies)
	}
}

func TestCreateVerify_FullRoundTrip(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "data")
	mustMkdir(t, filepath.Join(root, "alice", "user", "sub"))
	mustWrite(t, filepath.Join(root, "alice", "user", "a.txt"), []byte("hello backup"))
	mustWrite(t, filepath.Join(root, "alice", "user", "sub", "b.bin"), bytes.Repeat([]byte{7}, 1024))
	_ = os.Symlink("../a.txt", filepath.Join(root, "alice", "user", "sub", "link.txt")) // 无权限平台跳过
	hardA := filepath.Join(root, "alice", "user", "hard-a.txt")
	hardB := filepath.Join(root, "alice", "user", "hard-b.txt")
	mustWrite(t, hardA, []byte("same-content"))
	_ = os.Link(hardA, hardB) // 平台不支持硬链接时退化为两普通文件（核心校验仍覆盖）
	if err := os.MkdirAll(filepath.Join(root, internalLockDir), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, internalLockDir, "server.lock"), []byte("lock"))

	cfg := &config.Config{
		StorageRoot:   root,
		ConfigVersion: 1,
		Volumes:       []config.VolumeConfig{{Name: "main", Root: root, Type: volume.TypeLocal}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	cfgData := []byte("storage_root: " + root + "\n")
	var buf bytes.Buffer
	manifest, err := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: cfg.ConfigVersion, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
	}, &buf)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if manifest.Config == nil || manifest.Config.SHA256 != sha256Hex(cfgData) {
		t.Fatalf("manifest config 记录不符: %+v", manifest.Config)
	}
	for _, e := range manifest.Entries {
		if strings.Contains(e.Path, internalLockDir) {
			t.Fatalf("内部锁目录不应进入归档: %+v", e)
		}
	}
	rep, err := Verify(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if rep.Format != Format || rep.Profile != ProfileFull || rep.Entries != len(manifest.Entries) {
		t.Fatalf("VerifyReport 不符: %+v", rep)
	}
	if rep.ConfigSHA256 != sha256Hex(cfgData) {
		t.Fatalf("ConfigSHA256 不符: %q", rep.ConfigSHA256)
	}
	if _, err := Verify(bytes.NewReader(buf.Bytes()[:buf.Len()/2])); err == nil {
		t.Fatal("截断归档应校验失败")
	}
}

func TestCreateVerify_ConfigProfileAndSymlinkSafety(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileConfig)
	if err != nil {
		t.Fatalf("BuildPlan config: %v", err)
	}
	if len(plan.Roots) != 0 {
		t.Fatalf("config profile 不应打包 root: %+v", plan.Roots)
	}
	var buf bytes.Buffer
	_, err = Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "c.yaml", ConfigData: []byte("addr: ':1'\n"),
	}, &buf)
	if err != nil {
		t.Fatalf("Create config: %v", err)
	}
	rep, err := Verify(bytes.NewReader(buf.Bytes()))
	if err != nil || rep.Profile != ProfileConfig || rep.Entries != 0 {
		t.Fatalf("Verify config: %+v err=%v", rep, err)
	}
	for _, tc := range []struct {
		rel, target string
		ok          bool
	}{
		{"a/b/link", "../c", true},
		{"link", "a/b", true},
		{"a/link", "../../outside", false},
		{"link", "/etc/passwd", false},
	} {
		err := validateSymlinkTarget(tc.rel, tc.target)
		if (err == nil) != tc.ok {
			t.Errorf("validateSymlinkTarget(%q,%q) err=%v want ok=%v", tc.rel, tc.target, err, tc.ok)
		}
	}
}

func TestSidecarAndPathValidation(t *testing.T) {
	t.Parallel()
	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	digest := sha256Hex([]byte("archive"))
	if err := os.WriteFile(archive, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := SHA256File(archive)
	if err != nil || got != digest {
		t.Fatalf("SHA256File=%q err=%v", got, err)
	}
	if werr := WriteSHA256Sidecar(archive, digest); werr != nil {
		t.Fatal(werr)
	}
	sd, ok, err := ReadSHA256Sidecar(archive)
	if err != nil || !ok || sd != digest {
		t.Fatalf("sidecar=%q ok=%v err=%v", sd, ok, err)
	}
	if err := validateRelEntryPath("../escape"); err == nil {
		t.Fatal("应拒绝逃逸路径")
	}
	if _, err := cleanArchiveEntryName("sproxy-backup/../x"); err == nil {
		t.Fatal("应拒绝归档路径穿越")
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
