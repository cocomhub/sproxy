// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestPruneOldPreRestoreBackups_KeepNewestAndOnlyMatching(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	target := filepath.Join(parent, "data")
	cfgTarget := filepath.Join(parent, "sproxy.yaml")
	oldDir := filepath.Join(parent, "data.pre-restore-20200101-000000.000000000")
	mustMkdir(t, filepath.Join(oldDir, "nested"))
	mustWrite(t, filepath.Join(oldDir, "nested", "old.txt"), []byte("old"))
	if err := os.Chmod(filepath.Join(oldDir, "nested"), 0o555); err != nil {
		t.Fatal(err)
	}
	midDir := filepath.Join(parent, "data.pre-restore-20210101-000000.000000000")
	mustMkdir(t, midDir)
	newDir := filepath.Join(parent, "data.pre-restore-20210101-000000.000000000-1")
	mustMkdir(t, newDir)
	mustWrite(t, filepath.Join(parent, "data.pre-restore-notatimestamp"), []byte("keep"))
	otherBase := filepath.Join(parent, "data2.pre-restore-20200101-000000.000000000")
	mustMkdir(t, otherBase)
	cfgBackup := filepath.Join(parent, "sproxy.yaml.pre-restore-20240101-000000.000000000")
	mustWrite(t, cfgBackup, []byte("old config"))

	plan := &RestorePlan{
		Roots:          []RestoreRoot{{RootID: "storage", Target: target}},
		ConfigOut:      cfgTarget,
		PreRestoreKeep: 2,
	}
	pruned, warnings := pruneOldPreRestoreBackups(plan, 2)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(pruned) != 1 || pruned[0] != oldDir {
		t.Fatalf("pruned=%v want [%s]", pruned, oldDir)
	}
	for _, gone := range []string{oldDir} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("旧备份应被删除 %s: %v", gone, err)
		}
	}
	for _, kept := range []string{midDir, newDir, filepath.Join(parent, "data.pre-restore-notatimestamp"), otherBase, cfgBackup} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("应保留 %s: %v", kept, err)
		}
	}
	// 再保留 1 份：剩时间戳最新且 seq 最大的 -1。
	pruned2, _ := pruneOldPreRestoreBackups(plan, 1)
	if len(pruned2) != 1 || pruned2[0] != midDir {
		t.Fatalf("第二次 pruned=%v want [%s]", pruned2, midDir)
	}
}

func TestApplyRestore_PreRestoreKeepPrunesAfterSuccess(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldStorage := filepath.Join(base, "old", "data")
	mustMkdir(t, oldStorage)
	mustWrite(t, filepath.Join(oldStorage, "new.txt"), []byte("restored"))
	cfg := &config.Config{StorageRoot: oldStorage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, cerr := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf); cerr != nil {
		t.Fatal(cerr)
	}
	archive := filepath.Join(base, "archive.tar.gz")
	if werr := os.WriteFile(archive, buf.Bytes(), 0o600); werr != nil {
		t.Fatal(werr)
	}
	restoreParent := filepath.Join(base, "restore")
	newTarget := filepath.Join(restoreParent, "data")
	mustMkdir(t, newTarget)
	mustWrite(t, filepath.Join(newTarget, "old-only.txt"), []byte("old"))
	hist2020 := filepath.Join(restoreParent, "data.pre-restore-20200101-000000.000000000")
	mustMkdir(t, hist2020)
	mustWrite(t, filepath.Join(hist2020, "a"), []byte("a"))
	hist2021 := filepath.Join(restoreParent, "data.pre-restore-20210101-000000.000000000")
	mustMkdir(t, hist2021)
	journal := filepath.Join(base, "journal.json")
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": newTarget},
		JournalPath: journal, Force: true, PreRestoreKeep: 2,
	})
	if err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	if len(report.PrunedPreRestore) != 1 || canonicalRootPath(report.PrunedPreRestore[0]) != canonicalRootPath(hist2020) {
		t.Fatalf("PrunedPreRestore=%v want [%s]", report.PrunedPreRestore, hist2020)
	}
	if _, err := os.Stat(hist2020); !os.IsNotExist(err) {
		t.Fatalf("2020 历史备份应删除: %v", err)
	}
	if _, err := os.Stat(hist2021); err != nil {
		t.Fatalf("2021 历史备份应保留: %v", err)
	}
	backups, _ := filepath.Glob(filepath.Join(restoreParent, "data.pre-restore-*"))
	if len(backups) != 2 {
		t.Fatalf("应保留最新 2 份 pre-restore 备份，got %v", backups)
	}
	if data, err := os.ReadFile(filepath.Join(newTarget, "new.txt")); err != nil || string(data) != "restored" {
		t.Fatalf("恢复内容不符: %v %q", err, data)
	}
	if _, err := os.Stat(filepath.Join(newTarget, "old-only.txt")); !os.IsNotExist(err) {
		t.Fatalf("旧目标文件应随 pre-restore 移走: %v", err)
	}
}

func TestBuildRestorePlan_RejectsNegativePreRestoreKeep(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	manifest := Manifest{Format: Format, Profile: ProfileConfig}
	_, err := BuildRestorePlan(filepath.Join(base, "a.tar.gz"), manifest, RestoreOptions{
		PreRestoreKeep: -1,
		JournalPath:    filepath.Join(base, "journal.json"),
	})
	if err == nil {
		t.Fatal("负数 --pre-restore-keep 应拒绝")
	}
}

func TestPruneOldPreRestoreBackups_DeletesReadOnlyFile(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	cfgTarget := filepath.Join(parent, "sproxy.yaml")
	oldCfg := filepath.Join(parent, "sproxy.yaml.pre-restore-20200101-000000.000000000")
	newCfg := filepath.Join(parent, "sproxy.yaml.pre-restore-20210101-000000.000000000")
	mustWrite(t, oldCfg, []byte("old config"))
	mustWrite(t, newCfg, []byte("new config"))
	// Windows 只读属性会阻止普通 os.Remove；Unix 下 chmod 0444 也可验证不回归。
	if err := os.Chmod(oldCfg, 0o444); err != nil {
		t.Fatal(err)
	}
	plan := &RestorePlan{ConfigOut: cfgTarget, PreRestoreKeep: 1}
	pruned, warnings := pruneOldPreRestoreBackups(plan, 1)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(pruned) != 1 || canonicalRootPath(pruned[0]) != canonicalRootPath(oldCfg) {
		t.Fatalf("pruned=%v want [%s]", pruned, oldCfg)
	}
	if _, err := os.Lstat(oldCfg); !os.IsNotExist(err) {
		t.Fatalf("只读旧配置备份应删除: %v", err)
	}
	if _, err := os.Lstat(newCfg); err != nil {
		t.Fatalf("新配置备份应保留: %v", err)
	}
}
