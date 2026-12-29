// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreLeaseBlocksConcurrentApplyAndRecover(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	if err := os.MkdirAll(filepath.Join(oldRoot, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "alice", "user", "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := buildTestArchive(t, oldRoot, []byte("storage_root: "+oldRoot+"\n"))
	target := filepath.Join(base, "target")
	configOut := filepath.Join(base, "out.yaml")
	journalPath := filepath.Join(base, "journal.json")

	held, err := acquireRestoreLocks([]string{target})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		ConfigOut:   configOut,
		JournalPath: journalPath,
	})
	if err == nil || !strings.Contains(err.Error(), "正在被另一个恢复操作占用") {
		t.Fatalf("并发 apply 应被恢复租约拒绝, got %v", err)
	}
	if _, serr := os.Stat(target); !os.IsNotExist(serr) {
		t.Fatalf("被租约拒绝时不得触碰目标: %v", serr)
	}

	j := &RestoreJournal{
		Format: RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: archive,
		Targets: []JournalTarget{{
			RootID: "storage", Target: target,
			Staging: filepath.Join(base, ".sproxy-restore-storage-z"),
			State:   JournalStateStaged,
		}},
	}
	if werr := writeRestoreJournal(journalPath, j); werr != nil {
		t.Fatal(werr)
	}
	if rerr := RecoverRestoreJournal(journalPath); rerr == nil || !strings.Contains(rerr.Error(), "正在被另一个恢复操作占用") {
		t.Fatalf("并发 recover 应被恢复租约拒绝, got %v", rerr)
	}
	if _, serr := os.Stat(journalPath); serr != nil {
		t.Fatalf("被拒绝的 recover 不得删除 journal: %v", serr)
	}
	releaseRestoreLocks(held)

	if rerr := RecoverRestoreJournal(journalPath); rerr != nil {
		t.Fatalf("释放租约后 recover 应成功: %v", rerr)
	}
	if _, aerr := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": target},
		ConfigOut:   configOut,
		JournalPath: journalPath, Force: true,
	}); aerr != nil {
		t.Fatalf("释放租约后应可恢复: %v", aerr)
	}
}
