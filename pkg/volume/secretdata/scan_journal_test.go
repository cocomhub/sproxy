// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/audit"
)

// TestOpenAuditScanJournal_SaveAndDone 锁扫描进度写入审计 WAL 作用域（重启可找回未完成
// 扫描作用域；完成后 MarkDone 不再出现在未完成列表中）。
func TestOpenAuditScanJournal_SaveAndDone(t *testing.T) {
	t.Parallel()
	svc, err := audit.New(audit.Options{Journal: audit.NewMemoryJournal()})
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	ctx := context.Background()
	id1 := ScanScopeID("alice", "vault")
	id2 := ScanScopeID("alice", "vault")
	if id1 != id2 || !strings.HasPrefix(string(id1), "volscan.") {
		t.Fatalf("作用域 ID 必须确定性且带 volscan 前缀: %q / %q", id1, id2)
	}
	j, err := OpenAuditScanJournal(ctx, svc, "alice", "vault")
	if err != nil || j == nil {
		t.Fatalf("OpenAuditScanJournal: j=%v err=%v", j, err)
	}
	if serr := j.Save(ctx, scanCheckpointPhaseFileMetas, 3, 10); serr != nil {
		t.Fatalf("Save: %v", serr)
	}
	infos, err := svc.ListScopes(ctx, audit.ScopeStateFilter{UnfinishedOnly: true})
	if err != nil {
		t.Fatalf("ListScopes: %v", err)
	}
	found := false
	for _, info := range infos {
		if info.Scope == id1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("保存进度后作用域应出现在未完成列表: %+v", infos)
	}
	if derr := j.MarkDone(ctx); derr != nil {
		t.Fatalf("MarkDone: %v", derr)
	}
	infos, err = svc.ListScopes(ctx, audit.ScopeStateFilter{UnfinishedOnly: true})
	if err != nil {
		t.Fatalf("ListScopes(after done): %v", err)
	}
	for _, info := range infos {
		if info.Scope == id1 {
			t.Fatalf("MarkDone 后作用域不应仍在未完成列表: %+v", info)
		}
	}
}

// TestOpenAuditScanJournal_MarkDoneWithoutSaveWritesNothing 锁完整快照命中/未实际扫描时
// MarkDone 不向 WAL 追加冗余 KindDone（避免每次启动每卷一条）。
func TestOpenAuditScanJournal_MarkDoneWithoutSaveWritesNothing(t *testing.T) {
	t.Parallel()
	svc, err := audit.New(audit.Options{Journal: audit.NewMemoryJournal()})
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	ctx := context.Background()
	j, err := OpenAuditScanJournal(ctx, svc, "alice", "vault")
	if err != nil || j == nil {
		t.Fatalf("OpenAuditScanJournal: j=%v err=%v", j, err)
	}
	if derr := j.MarkDone(ctx); derr != nil {
		t.Fatalf("MarkDone(no save): %v", derr)
	}
	all, lerr := svc.ListScopes(ctx, audit.ScopeStateFilter{})
	if lerr != nil {
		t.Fatalf("ListScopes: %v", lerr)
	}
	if len(all) != 0 {
		t.Fatalf("未 Save 的 MarkDone 不得写 WAL（scopes=%+v）", all)
	}
}

// TestOpenAuditScanJournal_SameProcessReopen 锁同进程同名卷重建/重扫可继续记录进度：
// 首次扫描 MarkDone 后，新 journal 再 Save 会 Reopen 作用域，ListScopes 重新视为未完成。
func TestOpenAuditScanJournal_SameProcessReopen(t *testing.T) {
	t.Parallel()
	svc, err := audit.New(audit.Options{Journal: audit.NewMemoryJournal()})
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	ctx := context.Background()
	id := ScanScopeID("alice", "vault")
	j1, gerr := OpenAuditScanJournal(ctx, svc, "alice", "vault")
	if gerr != nil || j1 == nil {
		t.Fatalf("Open1: j=%v err=%v", j1, gerr)
	}
	if serr := j1.Save(ctx, "containers", 1, 2); serr != nil {
		t.Fatalf("Save1: %v", serr)
	}
	if derr := j1.MarkDone(ctx); derr != nil {
		t.Fatalf("MarkDone1: %v", derr)
	}
	j2, gerr := OpenAuditScanJournal(ctx, svc, "alice", "vault")
	if gerr != nil || j2 == nil {
		t.Fatalf("Open2: j=%v err=%v", j2, gerr)
	}
	if serr := j2.Save(ctx, "file_metas", 1, 2); serr != nil {
		t.Fatalf("Save2(reopen): %v", serr)
	}
	unfinished, lerr := svc.ListScopes(ctx, audit.ScopeStateFilter{UnfinishedOnly: true})
	if lerr != nil {
		t.Fatalf("ListScopes: %v", lerr)
	}
	found := false
	for _, info := range unfinished {
		if info.Scope == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("同进程重扫 Save 后应重新出现在未完成列表: %+v", unfinished)
	}
	if derr := j2.MarkDone(ctx); derr != nil {
		t.Fatalf("MarkDone2: %v", derr)
	}
}
