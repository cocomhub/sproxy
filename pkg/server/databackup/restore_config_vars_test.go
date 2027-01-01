// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestApplyRestore_BaseDirAndPathVarsConfigRewritten(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	cfgDir := filepath.Join(base, "config")
	oldBase := filepath.Join(base, "old-base")
	newBase := filepath.Join(base, "new-base")
	mustMkdir(t, cfgDir)
	mustMkdir(t, filepath.Join(oldBase, "data", "alice", "user"))
	mustWrite(t, filepath.Join(oldBase, "data", "alice", "user", "a.txt"), []byte("path-vars-content"))
	mustMkdir(t, filepath.Join(oldBase, "vol"))
	mustWrite(t, filepath.Join(oldBase, "vol", "v.txt"), []byte("vol-content"))
	mustMkdir(t, filepath.Join(oldBase, "cache"))
	mustWrite(t, filepath.Join(oldBase, "cache", "c.bin"), []byte("cache-content"))
	mustMkdir(t, filepath.Join(oldBase, "state"))
	pathsFile := filepath.Join(cfgDir, "sproxy.paths.yaml")
	mustWrite(t, pathsFile, []byte("variables:\n  BASE_DIR: "+oldBase+"\n  VOL_ROOT: "+filepath.Join(oldBase, "vol")+"\n"))
	rawCfg := strings.Join([]string{
		"config_version: 1",
		"base_dir: ${BASE_DIR}",
		"path_vars:",
		"  CACHE_ROOT: ${BASE_DIR}/cache",
		"storage_root: data",
		"volumes:",
		"  - name: main",
		"    root: data",
		"  - name: v2",
		"    type: local",
		"    root: ${VOL_ROOT}",
		"    extra:",
		"      index_snapshot_path: ${BASE_DIR}/data/meta/state/index.enc",
		"cache_pools:",
		"  - name: main",
		"    storages:",
		"      - path: ${CACHE_ROOT}",
		"state_store:",
		"  dir: state",
		"pikpak:",
		"  download_dir: ${BASE_DIR}/pikpak-dl",
		"repair_auto_backup_dir: ${BASE_DIR}/repair",
		"",
	}, "\n")
	cfgPath := filepath.Join(cfgDir, "sproxy.yaml")
	mustWrite(t, cfgPath, []byte(rawCfg))
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.BaseDir != oldBase || cfg.StorageRoot != filepath.Join(oldBase, "data") {
		t.Fatalf("路径变量未解析: base=%q storage=%q", cfg.BaseDir, cfg.StorageRoot)
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if plan.PathBaseDir != oldBase || len(plan.PathVariables) == 0 {
		t.Fatalf("plan 应记录路径解析快照: base=%q vars=%v", plan.PathBaseDir, plan.PathVariables)
	}
	archive := filepath.Join(base, "path-vars.tar.gz")
	f, createFileErr := os.Create(archive)
	if createFileErr != nil {
		t.Fatal(createFileErr)
	}
	if _, createErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", WorkDir: cfgDir, ConfigVersion: 1, ConfigPath: "sproxy.yaml",
		ConfigData: []byte(rawCfg), CreatedAt: time.Unix(1700000000, 0),
	}, f); createErr != nil {
		_ = f.Close()
		t.Fatalf("Create: %v", createErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	cfgOut := filepath.Join(base, "restored", "sproxy.yaml")
	if _, applyErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetBase:  newBase,
		ConfigOut:   cfgOut,
		JournalPath: filepath.Join(base, "journal.json"),
	}); applyErr != nil {
		t.Fatalf("ApplyRestore: %v", applyErr)
	}
	rawOut, readErr := os.ReadFile(cfgOut)
	if readErr != nil {
		t.Fatal(readErr)
	}
	outTxt := string(rawOut)
	for _, bad := range []string{oldBase, "${", "base_dir:", "path_vars:"} {
		if strings.Contains(outTxt, bad) {
			t.Fatalf("恢复配置仍残留 %q:\n%s", bad, outTxt)
		}
	}
	restored, loadErr := config.LoadConfig(cfgOut)
	if loadErr != nil {
		t.Fatalf("恢复配置应可加载: %v\n%s", loadErr, outTxt)
	}
	if restored.StorageRoot != filepath.Join(newBase, "data") {
		t.Fatalf("storage_root=%q", restored.StorageRoot)
	}
	if restored.CachePools[0].Storages[0].Path != filepath.Join(newBase, "cache", "main-0") {
		t.Fatalf("cache path=%q", restored.CachePools[0].Storages[0].Path)
	}
	if restored.StateStore.Dir != filepath.Join(newBase, "state") {
		t.Fatalf("state_store.dir=%q", restored.StateStore.Dir)
	}
	if restored.Volumes[1].Root != filepath.Join(newBase, "volumes", "v2") {
		t.Fatalf("volume v2 root=%q", restored.Volumes[1].Root)
	}
	if got := restored.Volumes[1].Extra["index_snapshot_path"]; got != filepath.Join(newBase, "data", "meta", "state", "index.enc") {
		t.Fatalf("extra.index_snapshot_path=%q", got)
	}
	cfgOutDir := filepath.Dir(cfgOut)
	if restored.Pikpak.DownloadDir != filepath.Join(cfgOutDir, "pikpak-dl") {
		t.Fatalf("pikpak.download_dir 未重定位: %q", restored.Pikpak.DownloadDir)
	}
	if restored.RepairAutoBackupDir != filepath.Join(cfgOutDir, "repair-backup") {
		t.Fatalf("repair_auto_backup_dir 未重定位: %q", restored.RepairAutoBackupDir)
	}
}
