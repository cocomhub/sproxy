// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestHandleList_RejectsInvalidPagination 显式非法 limit/offset（非整数 / limit<=0 /
// offset<0 / 溢出）必须 400，不得静默回落默认值。
func TestHandleList_RejectsInvalidPagination(t *testing.T) {
	t.Parallel()
	st := NewStore(slog.New(slog.DiscardHandler))
	if _, err := st.Create(Spec{Filename: "a.txt", TenantID: "alice", Rel: "user/a.txt", Owner: "alice", TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{store: st}
	cases := []struct{ name, query string }{
		{"limit_abc", "limit=abc"},
		{"limit_zero", "limit=0"},
		{"limit_negative", "limit=-1"},
		{"limit_overflow", "limit=999999999999999999999"},
		{"offset_abc", "offset=abc"},
		{"offset_negative", "offset=-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			svc.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/shares?"+c.query, nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "limit") && !strings.Contains(rec.Body.String(), "offset") {
				t.Fatalf("%s：错误体应提及 limit/offset，got %s", c.name, rec.Body.String())
			}
		})
	}
}
