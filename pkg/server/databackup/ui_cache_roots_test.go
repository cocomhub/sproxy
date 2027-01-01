// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestBuildPlanAndRestore_UICacheOverlayRoots(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	storage := filepath.Join(base, "storage")
	uiCache := filepath.Join(base, "ui-cache")
	mustMkdir(t, storage)
	mustMkdir(t, uiCache)
	mustWrite(t, filepath.Join(uiCache, "cached.bin"), []byte("ui-cache-content"))
	overlayPath := config.CachePoolsOverlayPath(storage)
	if err := config.SaveCachePoolsOverlay(overlayPath, []config.CachePoolConfig{{
		Name:     "uitest",
		Storages: []config.CacheStorageConfig{{Path: uiCache}},
	}}); err != nil {
		t.Fatalf("SaveCachePoolsOverlay: %v", err)
	}
	cfg := &config.Config{StorageRoot: storage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	found := false
	for _, r := range plan.Roots {
		if r.ID == "cache:uitest:0" && r.Kind == RootCache && r.Exists && r.CoveredBy == "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("动态 UI 缓存池外部盘应成为物理 root: %+v", plan.Roots)
	}
	archive := filepath.Join(base, "ui-cache-backup.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, createErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: 1, ConfigPath: "sproxy.yaml",
		ConfigData: []byte("storage_root: " + storage + "\n"), CreatedAt: time.Unix(1700000000, 0),
	}, f); createErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", createErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	newStorage := filepath.Join(base, "new-storage")
	newUICache := filepath.Join(base, "new-ui-cache")
	cfgOut := filepath.Join(base, "restored.yaml")
	if _, restoreErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap: map[string]string{
			"storage":        newStorage,
			"cache:uitest:0": newUICache,
		},
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	}); restoreErr != nil {
		t.Fatalf("ApplyRestore: %v", restoreErr)
	}
	if data, readErr := os.ReadFile(filepath.Join(newUICache, "cached.bin")); readErr != nil || string(data) != "ui-cache-content" {
		t.Fatalf("动态 UI 缓存内容未恢复: %v %q", readErr, data)
	}
	pools, err := config.LoadCachePoolsOverlay(config.CachePoolsOverlayPath(newStorage))
	if err != nil {
		t.Fatalf("LoadCachePoolsOverlay restored: %v", err)
	}
	if len(pools) != 1 || len(pools[0].Storages) != 1 || pools[0].Storages[0].Path != newUICache {
		t.Fatalf("恢复后的 UI 缓存池路径未改写: %+v", pools)
	}
}

func TestBuildPlan_UICacheOverlayCorruptFailsClosed(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storage := filepath.Join(base, "storage")
	mustMkdir(t, filepath.Join(storage, "meta"))
	mustWrite(t, config.CachePoolsOverlayPath(storage), []byte("version: 99\npools: []\n"))
	_, err := BuildPlan(&config.Config{StorageRoot: storage, ConfigVersion: 1}, ProfileFull)
	if err == nil {
		t.Fatal("损坏的动态缓存池覆盖文件应 fail-closed，不得静默漏备份")
	}
}
