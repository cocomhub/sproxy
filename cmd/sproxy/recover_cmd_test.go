// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/databackup"
)

func TestRestoreRecoverCLI_DryRunLeavesJournal(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "data")
	staging := filepath.Join(base, ".sproxy-restore-storage-x")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(base, "journal.json")
	j := databackup.RestoreJournal{
		Format: databackup.RestoreJournalFormat, StartedAt: "2026-01-01T00:00:00Z", ArchivePath: "archive.tar.gz",
		Targets: []databackup.JournalTarget{{RootID: "storage", Target: target, Staging: staging, State: databackup.JournalStateStaged}},
	}
	data, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runRestoreRecover(restoreRecoverOptions{Journal: journalPath, DryRun: true, JSON: true}, &out); err != nil {
		t.Fatalf("dry-run json: %v", err)
	}
	var resp struct {
		Success bool   `json:"success"`
		DryRun  bool   `json:"dry_run"`
		Archive string `json:"archive"`
		Targets int    `json:"targets"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("json: %v %s", err, out.String())
	}
	if !resp.Success || !resp.DryRun || resp.Archive != "archive.tar.gz" || resp.Targets != 1 {
		t.Fatalf("resp=%+v", resp)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("dry-run 不应删除 journal: %v", err)
	}
	out.Reset()
	if err := runRestoreRecover(restoreRecoverOptions{Journal: journalPath, DryRun: true}, &out); err != nil {
		t.Fatalf("dry-run text: %v", err)
	}
	if !strings.Contains(out.String(), "dry-run") || !strings.Contains(out.String(), "archive=archive.tar.gz") {
		t.Fatalf("text=%s", out.String())
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("text dry-run 不应删除 journal: %v", err)
	}
}
