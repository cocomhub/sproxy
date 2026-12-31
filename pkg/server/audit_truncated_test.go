// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// audit_truncated_test.go 钉住读面契约：`/api/audit` 的 limit 截断必须显式（`truncated`）。
//
// 背景（2026-12-04）：`total` 此前恒等于本次返回条数 ⇒ limit 截断时客户端无法区分
// 「就这么多」与「还有更早的历史」。审计面板据此会误导管理员「事件只有这些」。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/server/auditview"
)

// auditJournalWith 构造带 n 条事件的 journal（升序时间）。
func auditJournalWith(t *testing.T, n int) *audit.FileJournal {
	t.Helper()
	j, err := audit.NewFileJournal(audit.FileJournalConfig{
		Dir: filepath.Join(t.TempDir(), "hot"), Layout: audit.LayoutGlobal, GlobalName: "audit.log",
		SyncMode: audit.SyncNone, MaxSize: 1 << 20, MaxArchives: 2,
	})
	if err != nil {
		t.Fatalf("NewFileJournal: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	for i := range n {
		if aerr := j.Append(audit.Entry{Scope: "system", Kind: audit.KindEvent, Action: "t",
			TS: time.Unix(int64(1700000000+i), 0).UTC()}); aerr != nil {
			t.Fatalf("Append #%d: %v", i, aerr)
		}
	}
	return j
}

// TestAuditHandler_TruncatedWhenLimitHit limit 截断 ⇒ truncated=true；未截断 ⇒ 不误报。
func TestAuditHandler_TruncatedWhenLimitHit(t *testing.T) {
	t.Parallel()
	const total = 5
	j := auditJournalWith(t, total)
	var cfgp atomic.Pointer[Config]
	cfgp.Store(Default())
	h := &Handlers{auditJournal: j, cfgPtr: &cfgp}

	get := func(limit string) auditview.Response {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/audit?limit="+limit, nil)
		// 审计读面仅管理员（M1-11 P0）：用管理员主体放行，本用例只验截断语义。
		req = req.WithContext(permCtxPrincipal(&Principal{AK: "", Role: "admin"}))
		h.auditView().HandleList(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("limit=%s 状态=%d body=%s", limit, rec.Code, rec.Body.String())
		}
		var resp auditview.Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应: %v", err)
		}
		return resp
	}

	// ① limit < 总数 ⇒ 截断标记 + 恰好 limit 条。
	if resp := get("2"); !resp.Truncated || len(resp.Events) != 2 {
		t.Fatalf("limit=2（共 %d 条）应 truncated 且只回 2 条：%+v", total, resp)
	}
	// ② limit >= 总数 ⇒ 不截断（不得误报）。
	if resp := get("10"); resp.Truncated || len(resp.Events) != total {
		t.Fatalf("limit=10（共 %d 条）不应 truncated：%+v", total, resp)
	}
	// ③ limit 恰等于总数 ⇒ 不截断（边界：不能因为「刚好装满」就说还有更多）。
	if resp := get("5"); resp.Truncated || len(resp.Events) != total {
		t.Fatalf("limit=total 不应 truncated（边界）：%+v", resp)
	}
}
