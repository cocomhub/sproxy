// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func makePlanReuseArchive(t *testing.T) (base, archive string) {
	t.Helper()
	base = t.TempDir()
	oldStorage := filepath.Join(base, "old", "data")
	mustMkdir(t, filepath.Join(oldStorage, "alice", "user"))
	mustWrite(t, filepath.Join(oldStorage, "alice", "user", "a.txt"), []byte("reuse-content"))
	cfg := &config.Config{StorageRoot: oldStorage, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf); err != nil {
		t.Fatal(err)
	}
	archive = filepath.Join(base, "archive.tar.gz")
	if werr := os.WriteFile(archive, buf.Bytes(), 0o600); werr != nil {
		t.Fatal(werr)
	}
	return base, archive
}

func TestApplyRestoreWithPlan_RoundTrip(t *testing.T) {
	t.Parallel()
	base, archive := makePlanReuseArchive(t)
	manifest, _, err := VerifyArchiveFile(archive, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "restored", "data")
	opts := RestoreOptions{TargetMap: map[string]string{"storage": target}, JournalPath: filepath.Join(base, "journal.json")}
	plan, err := BuildRestorePlan(archive, manifest, opts)
	if err != nil {
		t.Fatal(err)
	}
	report, err := ApplyRestoreWithPlan(context.Background(), archive, plan, opts)
	if err != nil {
		t.Fatalf("ApplyRestoreWithPlan: %v", err)
	}
	if report.Stats != SummarizeManifest(manifest) {
		t.Fatalf("report stats=%+v want %+v", report.Stats, SummarizeManifest(manifest))
	}
	if data, rerr := os.ReadFile(filepath.Join(target, "alice", "user", "a.txt")); rerr != nil || string(data) != "reuse-content" {
		t.Fatalf("恢复内容不符: %v %q", rerr, data)
	}
}

func TestApplyRestoreWithPlan_RejectsArchiveChangedAndPathMismatch(t *testing.T) {
	t.Parallel()
	base, archive := makePlanReuseArchive(t)
	manifest, _, err := VerifyArchiveFile(archive, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "restored", "data")
	opts := RestoreOptions{TargetMap: map[string]string{"storage": target}, JournalPath: filepath.Join(base, "journal.json")}
	plan, err := BuildRestorePlan(archive, manifest, opts)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "other.tar.gz")
	if werr := os.WriteFile(other, []byte("not archive"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	if _, aerr := ApplyRestoreWithPlan(context.Background(), other, plan, opts); aerr == nil || !strings.Contains(aerr.Error(), "归档路径") {
		t.Fatalf("plan/archive 路径不一致应拒绝, got %v", aerr)
	}
	// 在 plan 生成后破坏归档：提取阶段应按 manifest 校验失败并回滚，不能盲信 plan。
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if werr := os.WriteFile(archive, raw[:len(raw)/2], 0o600); werr != nil {
		t.Fatal(werr)
	}
	if _, aerr := ApplyRestoreWithPlan(context.Background(), archive, plan, opts); aerr == nil {
		t.Fatal("归档被篡改/截断后应失败")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("失败后不应留下目标: %v", err)
	}
}
