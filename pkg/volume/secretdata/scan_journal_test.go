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
