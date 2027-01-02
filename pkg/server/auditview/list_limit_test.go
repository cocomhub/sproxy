// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package auditview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/audit"
)

// TestHandleList_LimitZeroAndInvalid limit 是文档声明的非负整数：0 必须返回空页
// （truncated 如实反映还有历史），非整数/负数必须 400（不得静默回落默认 100）。
func TestHandleList_LimitZeroAndInvalid(t *testing.T) {
	t.Parallel()
	svc := newMemoryAuditSvc(t, 3, "login")
	s := New(Deps{ReadAllowed: avAllow, Service: func() *audit.Service { return svc }})
	for _, raw := range []string{"abc", "-1", "1.5"} {
		rec := httptest.NewRecorder()
		s.HandleList(rec, avReq("/api/audit?limit="+raw))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("limit=%q 应 400，got %d body=%s", raw, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	s.HandleList(rec, avReq("/api/audit?limit=0"))
	if rec.Code != http.StatusOK {
		t.Fatalf("limit=0 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"events":null`) {
		t.Fatalf("空页 events 必须为 [] 而非 null：%s", rec.Body.String())
	}
	var out Response
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if len(out.Events) != 0 || out.Total != 0 {
		t.Fatalf("limit=0 应返回空 events（total=0），got len=%d total=%d", len(out.Events), out.Total)
	}
	if !out.Truncated {
		t.Fatal("还有 3 条历史时 limit=0 必须 truncated=true")
	}
}
