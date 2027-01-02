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

func TestCreateAndRestoreProgressCallbacks(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storage := filepath.Join(base, "old", "data")
	mustMkdir(t, filepath.Join(storage, "alice", "user"))
	mustWrite(t, filepath.Join(storage, "alice", "user", "a.txt"), []byte("hello"))
	mustWrite(t, filepath.Join(storage, "alice", "user", "b.txt"), []byte("world!"))
	cfg := &config.Config{StorageRoot: storage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var createEvents []Progress
	var buf bytes.Buffer
	manifest, err := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1,
		Progress: func(p Progress) {
			createEvents = append(createEvents, p)
		},
	}, &buf)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(createEvents) == 0 {
		t.Fatal("Create 未触发 progress 回调")
	}
	for i := 1; i < len(createEvents); i++ {
		if createEvents[i].Entries != createEvents[i-1].Entries+1 {
			t.Fatalf("create progress 条目非递增: %+v -> %+v", createEvents[i-1], createEvents[i])
		}
	}
	last := createEvents[len(createEvents)-1]
	wantStats := SummarizeManifest(manifest)
	if last.Entries != wantStats.Entries || last.Files != wantStats.Files || last.Dirs != wantStats.Dirs ||
		last.TotalBytes != wantStats.TotalBytes || last.Root == "" || last.Path == "" {
		t.Fatalf("create 最终 progress=%+v want %+v", last, wantStats)
	}
	archive := filepath.Join(base, "archive.tar.gz")
	if serr := os.WriteFile(archive, buf.Bytes(), 0o600); serr != nil {
		t.Fatal(serr)
	}
	var restoreEvents []Progress
	report, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": filepath.Join(base, "restored", "data")},
		JournalPath: filepath.Join(base, "journal.json"),
		Progress: func(p Progress) {
			restoreEvents = append(restoreEvents, p)
		},
	})
	if err != nil {
		t.Fatalf("ApplyRestore: %v", err)
	}
	if len(restoreEvents) == 0 {
		t.Fatal("restore 未触发 progress 回调")
	}
	lastR := restoreEvents[len(restoreEvents)-1]
	if lastR.Entries != wantStats.Entries || lastR.TotalBytes != wantStats.TotalBytes || lastR.Files != wantStats.Files {
		t.Fatalf("restore 最终 progress=%+v want %+v", lastR, wantStats)
	}
	if report.Stats != wantStats {
		t.Fatalf("report stats=%+v want %+v", report.Stats, wantStats)
	}
}

func TestProgressLargeFileByteCallbacks(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storage := filepath.Join(base, "old", "data")
	mustMkdir(t, filepath.Join(storage, "alice", "user"))
	payload := bytes.Repeat([]byte("x"), 17<<20)
	mustWrite(t, filepath.Join(storage, "alice", "user", "big.bin"), payload)
	cfg := &config.Config{StorageRoot: storage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var createEvents []Progress
	var buf bytes.Buffer
	manifest, err := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1,
		Progress: func(p Progress) {
			createEvents = append(createEvents, p)
		},
	}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	want := SummarizeManifest(manifest)
	if !hasPartialProgress(createEvents, want.TotalBytes) {
		t.Fatalf("create 未产生大文件中间进度事件: %+v", createEvents)
	}
	if !monotonicProgress(createEvents) {
		t.Fatalf("create progress 非单调: %+v", createEvents)
	}
	archive := filepath.Join(base, "large.tar.gz")
	if werr := os.WriteFile(archive, buf.Bytes(), 0o600); werr != nil {
		t.Fatal(werr)
	}
	var verifyEvents []Progress
	if _, _, err := VerifyArchiveFileWithOptions(archive, nil, "", VerifyOptions{
		Progress: func(p Progress) {
			verifyEvents = append(verifyEvents, p)
		},
	}); err != nil {
		t.Fatalf("VerifyArchiveFileWithOptions: %v", err)
	}
	if !hasPartialProgress(verifyEvents, want.TotalBytes) {
		t.Fatalf("verify 未产生大文件中间进度事件: %+v", verifyEvents)
	}
	if !monotonicProgress(verifyEvents) {
		t.Fatalf("verify progress 非单调: %+v", verifyEvents)
	}
	if lastV := verifyEvents[len(verifyEvents)-1]; lastV.TotalBytes != want.TotalBytes || lastV.Entries != want.Entries {
		t.Fatalf("verify 最终 progress=%+v want %+v", lastV, want)
	}
	var restoreEvents []Progress
	if _, err := ApplyRestore(context.Background(), archive, RestoreOptions{
		TargetMap:   map[string]string{"storage": filepath.Join(base, "restored", "data")},
		JournalPath: filepath.Join(base, "journal.json"),
		Progress: func(p Progress) {
			restoreEvents = append(restoreEvents, p)
		},
	}); err != nil {
		t.Fatal(err)
	}
	if !hasPartialProgress(restoreEvents, want.TotalBytes) {
		t.Fatalf("restore 未产生大文件中间进度事件: %+v", restoreEvents)
	}
	if !monotonicProgress(restoreEvents) {
		t.Fatalf("restore progress 非单调: %+v", restoreEvents)
	}
}

func hasPartialProgress(events []Progress, total int64) bool {
	for _, p := range events {
		if p.TotalBytes > 0 && p.TotalBytes < total && p.Path != "" {
			return true
		}
	}
	return false
}

func monotonicProgress(events []Progress) bool {
	var prev int64
	for _, p := range events {
		if p.TotalBytes < prev {
			return false
		}
		prev = p.TotalBytes
	}
	return true
}
