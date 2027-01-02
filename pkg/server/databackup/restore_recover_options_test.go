// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoverRestoreJournalWithOptions_DryRunDoesNotMutate(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "data")
	pre := target + ".pre-restore-x"
	staging := filepath.Join(base, ".sproxy-restore-storage-test")
	if err := os.MkdirAll(pre, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pre, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "new.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(base, ".sproxy-restore-journal.json")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz", ArchiveSHA256: "abc123",
		Targets: []JournalTarget{{RootID: "storage", Target: target, Staging: staging, PreRestore: pre, TargetExisted: true, State: JournalStatePromoted}},
	}
	if err := writeRestoreJournal(journalPath, j); err != nil {
		t.Fatal(err)
	}
	rep, err := RecoverRestoreJournalWithOptions(journalPath, RecoverOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !rep.DryRun || rep.ArchivePath != "a.tar.gz" || rep.ArchiveSHA256 != "abc123" || rep.Targets != 1 || rep.HasConfig || rep.StartedAt == "" {
		t.Fatalf("report=%+v", rep)
	}
	if _, serr := os.Stat(journalPath); serr != nil {
		t.Fatalf("dry-run 不应删除 journal: %v", serr)
	}
	if _, nerr := os.Stat(filepath.Join(target, "new.txt")); nerr != nil {
		t.Fatalf("dry-run 不应修改 target: %v", nerr)
	}
	if _, oerr := os.Stat(filepath.Join(target, "old.txt")); !os.IsNotExist(oerr) {
		t.Fatalf("dry-run 不应恢复旧目标: %v", oerr)
	}
	if _, sterr := os.Stat(staging); sterr != nil {
		t.Fatalf("dry-run 不应清理 staging: %v", sterr)
	}
	// 真实 recover 应完成回滚并删除 journal。
	rep2, err := RecoverRestoreJournalWithOptions(journalPath, RecoverOptions{})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if rep2.DryRun || rep2.Targets != 1 {
		t.Fatalf("recover report=%+v", rep2)
	}
	if data, err := os.ReadFile(filepath.Join(target, "old.txt")); err != nil || string(data) != "old" {
		t.Fatalf("真实 recover 应恢复旧目标: %v %q", err, data)
	}
	if _, err := os.Stat(journalPath); !os.IsNotExist(err) {
		t.Fatalf("真实 recover 应删除 journal: %v", err)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("真实 recover 应清理 staging: %v", err)
	}
}

func TestReadRestoreJournalRejectsPathCollision(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "target")
	staging := filepath.Join(base, ".sproxy-restore-1")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
		Targets: []JournalTarget{
			{RootID: "storage", Target: target, Staging: staging, State: JournalStateStaged},
			{RootID: "external", Target: target, Staging: filepath.Join(base, ".sproxy-restore-2"), State: JournalStateStaged},
		},
	}
	path := filepath.Join(base, "journal.json")
	if err := writeRestoreJournal(path, j); err != nil {
		t.Fatal(err)
	}
	if _, err := readRestoreJournal(path); err == nil || !strings.Contains(err.Error(), "路径冲突") {
		t.Fatalf("重复 target 路径应拒绝, got %v", err)
	}
}

func TestReadRestoreJournalRejectsNestedTargetAndConfig(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "root")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
		Targets: []JournalTarget{
			{RootID: "storage", Target: target, Staging: filepath.Join(base, ".sproxy-restore-1"), State: JournalStateStaged},
		},
		Config: &JournalFile{
			Target: filepath.Join(target, "sproxy.yaml"), Staging: filepath.Join(target, ".sproxy-restore-config-1"),
			State: JournalStateStaged,
		},
	}
	path := filepath.Join(base, "journal.json")
	if err := writeRestoreJournal(path, j); err != nil {
		t.Fatal(err)
	}
	if _, err := readRestoreJournal(path); err == nil || !strings.Contains(err.Error(), "路径重叠") {
		t.Fatalf("config 位于 target 内应拒绝, got %v", err)
	}
}

func TestReadRestoreJournalRejectsUnknownState(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "data")
	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "a.tar.gz",
		Targets: []JournalTarget{{
			RootID: "storage", Target: target, Staging: filepath.Join(base, ".sproxy-restore-1"), State: "bogus",
		}},
	}
	path := filepath.Join(base, "journal.json")
	if err := writeRestoreJournal(path, j); err != nil {
		t.Fatal(err)
	}
	if _, err := readRestoreJournal(path); err == nil || !strings.Contains(err.Error(), "未知 state") {
		t.Fatalf("未知 state 应拒绝, got %v", err)
	}
}
