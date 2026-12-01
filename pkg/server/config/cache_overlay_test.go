// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
)

func testPoolDecl(name, path string) config.CachePoolConfig {
	return config.CachePoolConfig{
		Name:     name,
		Storages: []config.CacheStorageConfig{{Path: path, MaxBytes: sizex.ByteSize(1 << 20)}},
	}
}

// TestCachePoolsOverlay_RoundTrip 锁定覆盖文件读写往返与「无文件 = 空」。
func TestCachePoolsOverlay_RoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := config.CachePoolsOverlayPath(dir)
	if got, err := config.LoadCachePoolsOverlay(path); err != nil || got != nil {
		t.Fatalf("首次加载 = %v/%v, want nil/nil", got, err)
	}
	want := []config.CachePoolConfig{testPoolDecl("ui-pool", filepath.Join(dir, "disk"))}
	if err := config.SaveCachePoolsOverlay(path, want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := config.LoadCachePoolsOverlay(path)
	if err != nil || len(got) != 1 || got[0].Name != "ui-pool" {
		t.Fatalf("Load = %+v/%v, want ui-pool", got, err)
	}
	if got[0].Storages[0].MaxBytes != sizex.ByteSize(1<<20) {
		t.Fatalf("max_bytes 丢失: %+v", got[0].Storages[0])
	}
	// 原子写：目录里不得留下临时文件。
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
}

// TestCachePoolsOverlay_RejectsUnknownVersion 锁定版本守卫（未来格式不得被误读）。
func TestCachePoolsOverlay_RejectsUnknownVersion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := config.CachePoolsOverlayPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte("version: 99\npools: []\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := config.LoadCachePoolsOverlay(path); err == nil {
		t.Fatal("未知版本应报错")
	}
}

// TestApplyCachePoolsOverlay_YAMLPriorityAndOwnership 锁定合并语义：
// YAML 同名优先（skipped）、新池并入且标记 UI 归属、删除后覆盖列表收缩。
func TestApplyCachePoolsOverlay_YAMLPriorityAndOwnership(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{StorageRoot: dir}
	cfg.CachePools = []config.CachePoolConfig{testPoolDecl("yaml-pool", filepath.Join(dir, "d1"))}

	added, skipped := cfg.ApplyCachePoolsOverlay([]config.CachePoolConfig{
		testPoolDecl("yaml-pool", filepath.Join(dir, "d2")),
		testPoolDecl("ui-pool", filepath.Join(dir, "d3")),
	})
	if len(added) != 1 || added[0] != "ui-pool" {
		t.Fatalf("added = %v, want [ui-pool]", added)
	}
	if len(skipped) != 1 || skipped[0] != "yaml-pool" {
		t.Fatalf("skipped = %v, want [yaml-pool]", skipped)
	}
	if cfg.UICachePool("yaml-pool") {
		t.Fatal("YAML 池不得被标记为 UI 归属")
	}
	if !cfg.UICachePool("ui-pool") {
		t.Fatal("UI 池应标记归属")
	}
	if p, ok := cfg.CachePoolByName("yaml-pool"); !ok || p.Storages[0].Path != filepath.Join(dir, "d1") {
		t.Fatalf("YAML 同名池必须保持 YAML 声明: %+v", p)
	}
	if got := cfg.UICachePools(); len(got) != 1 || got[0].Name != "ui-pool" {
		t.Fatalf("UICachePools = %+v", got)
	}
	if !cfg.RemoveCachePool("ui-pool") || cfg.UICachePool("ui-pool") {
		t.Fatal("删除后应移除声明与归属")
	}
	if _, ok := cfg.CachePoolByName("ui-pool"); ok {
		t.Fatal("删除后不得再能按名查到")
	}
}
