// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versioning

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandleList_RejectsInvalidPagination 显式非法 limit/offset（非整数 / limit<=0 /
// offset<0）必须 400，不得静默回落默认值（与 cache 分页同口径）。
func TestHandleList_RejectsInvalidPagination(t *testing.T) {
	t.Parallel()
	f := newVerFixture(t, 10)
	f.writeUser(t, "p.txt", "v1")
	f.saveVersion(t, "p.txt")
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
			f.svc.HandleList(rec, vreq(http.MethodGet, "/api/versions?filename=p.txt&"+c.query, "alice", nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "limit") && !strings.Contains(rec.Body.String(), "offset") {
				t.Fatalf("%s：错误体应提及 limit/offset，got %s", c.name, rec.Body.String())
			}
		})
	}
}
