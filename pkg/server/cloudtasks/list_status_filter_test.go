// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestListTasks_RejectsUnknownStatus 未知 status 过滤值必须 400（不得静默返回 0 条）。
func TestListTasks_RejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Tasks: &stubTasks{listTotal: 1}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?status=bogus", nil)
	svc.ListTasks(rec, req, "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知 status 必须 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "status") {
		t.Fatalf("错误体应提及 status，got %s", rec.Body.String())
	}
	// 合法值（含 damaged）仍 200
	for _, st := range []string{"pending", "downloading", "completed", "failed", "cancelled", "damaged"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?status="+st, nil)
		svc.ListTasks(rec, req, "alice")
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%s 应 200，got %d body=%s", st, rec.Code, rec.Body.String())
		}
	}
}
