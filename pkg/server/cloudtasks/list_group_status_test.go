// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloud"
)

// TestListGroups_RejectsUnknownStatus 未知 status 过滤值必须 400（不得静默返回 0 组）。
func TestListGroups_RejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	groups := &stubGroups{listAll: []*cloud.CloudTaskGroup{{ID: "g1"}}, listFiltered: []*cloud.CloudTaskGroup{{ID: "g1"}}, listTotal: 1}
	svc := New(Deps{Groups: groups})
	rec := httptest.NewRecorder()
	svc.ListGroups(rec, httptest.NewRequest(http.MethodGet, "/api/cloud/groups?status=bogus", nil), "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知 status 必须 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "status") {
		t.Fatalf("错误体应提及 status，got %s", rec.Body.String())
	}
	// 合法值（含既有兼容值 running）仍 200
	for _, st := range []string{"pending", "downloading", "running", "completed", "failed", "cancelled"} {
		rec := httptest.NewRecorder()
		svc.ListGroups(rec, httptest.NewRequest(http.MethodGet, "/api/cloud/groups?status="+st, nil), "alice")
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%s 应 200，got %d body=%s", st, rec.Code, rec.Body.String())
		}
	}
}
