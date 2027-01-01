// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRewriteRestoreConfig_MapsOwnedAndRootContainedPaths(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	oldRoot := filepath.Join(base, "old-data")
	newRoot := filepath.Join(base, "new-data")
	cfgDir := filepath.Join(base, "restored")
	cfgOut := filepath.Join(cfgDir, "sproxy.yaml")
	oldSecrets := filepath.Join(oldRoot, "pikpak-secrets")
	oldDownload := filepath.Join(base, "old-pikpak-dl")
	oldRepair := filepath.Join(base, "old-repair-backup")
	oldIndex := filepath.Join(oldRoot, "meta", "state", "baidu", "secretdata-index.enc")
	oldMetaCache := filepath.Join(oldRoot, "meta", "state", "baidu", "metacache")
	pikpakBin := filepath.Join(base, "opt", "pikpak")
	pikpakInstall := filepath.Join(base, "opt", "pikpak-install")
	ffprobePath := filepath.Join(base, "opt", "ffprobe")
	raw := strings.Join([]string{
		"config_version: 1",
		"storage_root: " + oldRoot,
		"pikpak:",
		"  binary_path: " + pikpakBin,
		"  install_dir: " + pikpakInstall,
		"  download_dir: " + oldDownload,
		"  secrets_dir: " + oldSecrets,
		"repair_auto_backup_dir: " + oldRepair,
		"resolve_ffprobe_path: " + ffprobePath,
		"volumes:",
		"  - name: main",
		"    type: local",
		"    root: " + oldRoot,
		"  - name: baidu",
		"    type: secretdata",
		"    extra:",
		"      index_snapshot_path: " + oldIndex,
		"      meta_cache_dir: " + oldMetaCache,
		"",
	}, "\n")
	plan := &RestorePlan{
		ConfigOut: cfgOut,
		Manifest:  Manifest{WorkDir: base},
		PathMap:   []PathMapping{{OldRoot: oldRoot, NewRoot: newRoot}},
		Roots:     []RestoreRoot{{RootID: "storage", Target: newRoot}},
	}
	out, warnings, _, err := rewriteRestoreConfig([]byte(raw), plan, false)
	if err != nil {
		t.Fatalf("rewriteRestoreConfig: %v", err)
	}
	txt := string(out)
	for _, want := range []string{
		"storage_root: " + newRoot,
		"root: " + newRoot,
		"download_dir: " + filepath.Join(cfgDir, "pikpak-dl"),
		"secrets_dir: " + filepath.Join(newRoot, "pikpak-secrets"),
		"repair_auto_backup_dir: " + filepath.Join(cfgDir, "repair-backup"),
		"index_snapshot_path: " + filepath.Join(newRoot, "meta", "state", "baidu", "secretdata-index.enc"),
		"meta_cache_dir: " + filepath.Join(newRoot, "meta", "state", "baidu", "metacache"),
		"binary_path: " + pikpakBin,
		"resolve_ffprobe_path: " + ffprobePath,
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("恢复配置缺少 %q:\n%s", want, txt)
		}
	}
	if strings.Contains(txt, oldRoot) || strings.Contains(txt, oldDownload) || strings.Contains(txt, oldRepair) {
		t.Fatalf("恢复配置仍残留旧路径:\n%s", txt)
	}
	joined := strings.Join(warnings, "\n")
	for _, want := range []string{"pikpak.download_dir", "repair_auto_backup_dir", "pikpak.binary_path", "resolve_ffprobe_path"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warning 应包含 %s: %s", want, joined)
		}
	}
	// 输出必须是合法 YAML
	var doc map[string]any
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("输出不是合法 YAML: %v", err)
	}
	_ = os.Remove(cfgOut)
}
