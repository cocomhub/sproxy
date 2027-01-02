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

func TestApplyRestore_PortableConfigPreservesTemplates(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	cfgDir := filepath.Join(base, "config")
	oldBase := filepath.Join(base, "old-base")
	newBase := filepath.Join(base, "new-base")
	mustMkdir(t, cfgDir)
	mustMkdir(t, filepath.Join(oldBase, "data", "alice", "user"))
	mustWrite(t, filepath.Join(oldBase, "data", "alice", "user", "a.txt"), []byte("portable-content"))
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
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "portable.tar.gz")
	f, createFileErr := os.Create(archive)
	if createFileErr != nil {
		t.Fatal(createFileErr)
	}
	if _, createErr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", WorkDir: cfgDir, ConfigVersion: 1, ConfigPath: "sproxy.yaml",
		ConfigData: []byte(rawCfg), CreatedAt: time.Unix(1700000000, 0),
	}, f); createErr != nil {
		_ = f.Close()
		t.Fatal(createErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	cfgOut := filepath.Join(newBase, "sproxy.yaml")
	pathsOut := filepath.Join(newBase, "sproxy.paths.yaml")
	report, applyErr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetBase:     newBase,
		PortableConfig: true,
		PathsOut:       pathsOut,
		ConfigOut:      cfgOut,
		JournalPath:    filepath.Join(base, "portable-journal.json"),
	})
	if applyErr != nil {
		t.Fatalf("ApplyRestore portable: %v", applyErr)
	}
	if report.PathsOut != pathsOut {
		t.Fatalf("report.PathsOut=%q want %q", report.PathsOut, pathsOut)
	}
	if report.PathVariables["BASE_DIR"] != newBase {
		t.Fatalf("BASE_DIR=%q want %q", report.PathVariables["BASE_DIR"], newBase)
	}
	if report.PathVariables["CACHE_ROOT"] != filepath.Join(newBase, "cache", "main-0") {
		t.Fatalf("CACHE_ROOT=%q", report.PathVariables["CACHE_ROOT"])
	}
	if report.PathVariables["VOL_ROOT"] != filepath.Join(newBase, "volumes", "v2") {
		t.Fatalf("VOL_ROOT=%q", report.PathVariables["VOL_ROOT"])
	}
	rawOut, readErr := os.ReadFile(cfgOut)
	if readErr != nil {
		t.Fatal(readErr)
	}
	txt := string(rawOut)
	if strings.Contains(txt, oldBase) {
		t.Fatalf("portable 配置不应含旧 base 路径:\n%s", txt)
	}
	for _, token := range []string{"base_dir: ${BASE_DIR}", "storage_root: data", "path: ${CACHE_ROOT}", "root: ${VOL_ROOT}", "download_dir: ${BASE_DIR}/pikpak-dl"} {
		if !strings.Contains(txt, token) {
			t.Fatalf("portable 配置未保留模板 %q:\n%s", token, txt)
		}
	}
	restored, loadErr := config.LoadConfigWithOptions(cfgOut, config.PathLoadOptions{Vars: report.PathVariables})
	if loadErr != nil {
		t.Fatalf("portable 配置加绑定后应可加载: %v\n%s", loadErr, txt)
	}
	if restored.StorageRoot != filepath.Join(newBase, "data") ||
		restored.CachePools[0].Storages[0].Path != filepath.Join(newBase, "cache", "main-0") ||
		restored.Volumes[1].Root != filepath.Join(newBase, "volumes", "v2") ||
		restored.Pikpak.DownloadDir != filepath.Join(newBase, "pikpak-dl") {
		t.Fatalf("portable 解析结果不符: storage=%q cache=%q vol=%q pikpak=%q",
			restored.StorageRoot, restored.CachePools[0].Storages[0].Path, restored.Volumes[1].Root, restored.Pikpak.DownloadDir)
	}

	// 无 --target-base 时从 storage 目标推导新 base_dir（storage 旧相对路径为 data）
	newBase2 := filepath.Join(base, "new-base-2")
	cfgOut2 := filepath.Join(newBase2, "sproxy.yaml")
	report2, err2 := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap: map[string]string{
			"storage":      filepath.Join(newBase2, "data"),
			"volume:v2":    filepath.Join(newBase2, "volumes", "v2"),
			"cache:main:0": filepath.Join(newBase2, "cache", "main-0"),
			"state_store":  filepath.Join(newBase2, "state"),
		},
		PortableConfig: true,
		PathsOut:       filepath.Join(newBase2, "sproxy.paths.yaml"),
		ConfigOut:      cfgOut2,
		JournalPath:    filepath.Join(base, "portable-journal2.json"),
	})
	if err2 != nil {
		t.Fatalf("ApplyRestore portable derive: %v", err2)
	}
	if report2.PathVariables["BASE_DIR"] != newBase2 {
		t.Fatalf("推导 BASE_DIR=%q want %q", report2.PathVariables["BASE_DIR"], newBase2)
	}
}

func TestApplyRestore_PortableRelativizesAbsFieldsAndStripsMachinePathVars(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	cfgDir := filepath.Join(base, "config")
	oldBase := filepath.Join(base, "old-base")
	newBase := filepath.Join(base, "new-base")
	mustMkdir(t, cfgDir)
	mustMkdir(t, filepath.Join(oldBase, "data", "alice", "user"))
	mustWrite(t, filepath.Join(oldBase, "data", "alice", "user", "a.txt"), []byte("portable-content"))
	mustMkdir(t, filepath.Join(oldBase, "volumes", "absvol"))
	mustWrite(t, filepath.Join(oldBase, "volumes", "absvol", "abs.txt"), []byte("abs"))
	mustMkdir(t, filepath.Join(oldBase, "extliteral"))
	mustWrite(t, filepath.Join(oldBase, "extliteral", "var.txt"), []byte("var"))
	mustMkdir(t, filepath.Join(oldBase, "cache"))
	mustWrite(t, filepath.Join(oldBase, "cache", "cache.bin"), []byte("cache"))
	pathsFile := filepath.Join(cfgDir, "sproxy.paths.yaml")
	mustWrite(t, pathsFile, []byte("variables:\n  BASE_DIR: "+oldBase+"\n"))
	absVol := filepath.Join(oldBase, "volumes", "absvol")
	varVol := filepath.Join(oldBase, "extliteral")
	rawCfg := strings.Join([]string{
		"config_version: 1",
		"base_dir: ${BASE_DIR}",
		"path_vars:",
		"  CACHE_ROOT: ${BASE_DIR}/cache",
		"  EXT_LITERAL: " + varVol,
		"storage_root: " + filepath.Join(oldBase, "data"),
		"volumes:",
		"  - name: absvol",
		"    type: local",
		"    root: " + absVol,
		"  - name: varlit",
		"    type: local",
		"    root: ${EXT_LITERAL}",
		"cache_pools:",
		"  - name: p",
		"    storages:",
		"      - path: ${CACHE_ROOT}",
		"",
	}, "\n")
	cfgPath := filepath.Join(cfgDir, "sproxy.yaml")
	mustWrite(t, cfgPath, []byte(rawCfg))
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "portable-clean.tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", WorkDir: cfgDir, ConfigVersion: 1, ConfigPath: "sproxy.yaml",
		ConfigData: []byte(rawCfg), CreatedAt: time.Unix(1700000000, 0),
	}, f); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	cfgOut := filepath.Join(newBase, "sproxy.yaml")
	pathsOut := filepath.Join(newBase, "sproxy.paths.yaml")
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetBase:     newBase,
		PortableConfig: true,
		PathsOut:       pathsOut,
		ConfigOut:      cfgOut,
		JournalPath:    filepath.Join(base, "portable-clean-journal.json"),
	})
	if err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	rawOut, err := os.ReadFile(cfgOut)
	if err != nil {
		t.Fatal(err)
	}
	txt := string(rawOut)
	if strings.Contains(txt, oldBase) {
		t.Fatalf("portable 配置不应含旧绝对路径:\n%s", txt)
	}
	if strings.Contains(txt, "path_vars:") {
		t.Fatalf("portable 配置应移除已被 paths-out 接管的 path_vars:\n%s", txt)
	}
	for _, token := range []string{
		"base_dir: ${BASE_DIR}",
		"storage_root: data",
		"root: volumes/absvol",
		"root: ${EXT_LITERAL}",
		"path: ${CACHE_ROOT}",
	} {
		if !strings.Contains(txt, token) {
			t.Fatalf("portable 配置缺少 %q:\n%s", token, txt)
		}
	}
	if report.PathVariables["BASE_DIR"] != newBase ||
		report.PathVariables["CACHE_ROOT"] != filepath.Join(newBase, "cache", "p-0") ||
		report.PathVariables["EXT_LITERAL"] != filepath.Join(newBase, "volumes", "varlit") {
		t.Fatalf("bindings 不符: %v", report.PathVariables)
	}
	restored, err := config.LoadConfigWithOptions(cfgOut, config.PathLoadOptions{Vars: report.PathVariables})
	if err != nil {
		t.Fatalf("portable 配置 + bindings 应可加载: %v\n%s", err, txt)
	}
	if restored.StorageRoot != filepath.Join(newBase, "data") {
		t.Fatalf("storage_root=%q", restored.StorageRoot)
	}
	var absRoot, varRoot string
	for _, v := range restored.Volumes {
		switch v.Name {
		case "absvol":
			absRoot = v.Root
		case "varlit":
			varRoot = v.Root
		}
	}
	if absRoot != filepath.Join(newBase, "volumes", "absvol") || varRoot != filepath.Join(newBase, "volumes", "varlit") {
		t.Fatalf("volumes abs=%q var=%q", absRoot, varRoot)
	}
	if restored.CachePools[0].Storages[0].Path != filepath.Join(newBase, "cache", "p-0") {
		t.Fatalf("cache=%q", restored.CachePools[0].Storages[0].Path)
	}
}
