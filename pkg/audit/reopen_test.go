// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"context"
	"errors"
	"testing"
)

// TestScopeReopenAllowsNewScanProgress 锁 Reopen：确定性作用域完成后可在同进程重开，
// 新 Save 写入更大 Seq 状态使 ListScopes 重新视为未完成，再次 MarkDone 后恢复已完成。
func TestScopeReopenAllowsNewScanProgress(t *testing.T) {
	t.Parallel()
	svc, err := New(Options{Journal: NewMemoryJournal()})
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	ctx := context.Background()
	sc, err := svc.Open(ctx, ScopeID("volscan.alice.vault.abcd1234"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if serr := sc.Save(ctx, "scan.state", map[string]any{"phase": "a"}); serr != nil {
		t.Fatalf("Save: %v", serr)
	}
	if merr := sc.MarkDone(ctx); merr != nil {
		t.Fatalf("MarkDone: %v", merr)
	}
	if serr := sc.Save(ctx, "scan.state", map[string]any{"phase": "b"}); !errors.Is(serr, ErrScopeClosed) {
		t.Fatalf("MarkDone 后直接 Save 应 ErrScopeClosed，got %v", serr)
	}
	sc.Reopen()
	if serr := sc.Save(ctx, "scan.state", map[string]any{"phase": "b"}); serr != nil {
		t.Fatalf("Reopen 后 Save 应成功: %v", serr)
	}
	unfinished, err := svc.ListScopes(ctx, ScopeStateFilter{UnfinishedOnly: true})
	if err != nil {
		t.Fatalf("ListScopes: %v", err)
	}
	found := false
	for _, info := range unfinished {
		if info.Scope == sc.ID() {
			found = true
		}
	}
	if !found {
		t.Fatalf("重开并 Save 后作用域应重新出现在未完成列表: %+v", unfinished)
	}
	if merr := sc.MarkDone(ctx); merr != nil {
		t.Fatalf("第二次 MarkDone: %v", merr)
	}
	unfinished, err = svc.ListScopes(ctx, ScopeStateFilter{UnfinishedOnly: true})
	if err != nil {
		t.Fatalf("ListScopes(after done): %v", err)
	}
	for _, info := range unfinished {
		if info.Scope == sc.ID() {
			t.Fatalf("第二次 MarkDone 后不应仍在未完成列表: %+v", info)
		}
	}
}
