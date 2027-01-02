// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestResumeStrictBody 任务/组恢复端点：空体允许（默认 force=false），但畸形 JSON、
// 未知字段、尾部多余内容必须 400 且不得调用域恢复；bodyValidator 哈希不符仍 400。
func TestResumeStrictBody(t *testing.T) {
	t.Parallel()
	type resumeCase struct {
		name string
		body string
		code int
	}
	cases := []resumeCase{
		{name: "empty body allowed", body: "", code: http.StatusOK},
		{name: "malformed json", body: `{"force":true`, code: http.StatusBadRequest},
		{name: "unknown field", body: `{"force":true,"extra":1}`, code: http.StatusBadRequest},
		{name: "trailing json", body: `{"force":true} {"force":false}`, code: http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run("task/"+c.name, func(t *testing.T) {
			t.Parallel()
			tasks := &stubTasks{}
			svc := New(Deps{Tasks: tasks})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/t1/resume", strings.NewReader(c.body))
			req.SetPathValue("id", "t1")
			svc.ResumeTask(rec, req, "alice")
			if rec.Code != c.code {
				t.Fatalf("task resume status = %d, want %d: %s", rec.Code, c.code, rec.Body.String())
			}
			if c.code != http.StatusOK && tasks.resumeID != "" {
				t.Fatalf("解析失败不得调用 ResumeTask（resumeID=%q）", tasks.resumeID)
			}
			if c.code == http.StatusOK && (tasks.resumeID != "t1" || tasks.resumeOwner != "alice" || tasks.resumeForce) {
				t.Fatalf("空体恢复入参 = (%q,%t,%q)", tasks.resumeID, tasks.resumeForce, tasks.resumeOwner)
			}
		})
		t.Run("group/"+c.name, func(t *testing.T) {
			t.Parallel()
			groups := &stubGroups{}
			svc := New(Deps{Groups: groups})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/cloud/groups/g1/resume", strings.NewReader(c.body))
			req.SetPathValue("id", "g1")
			svc.ResumeGroup(rec, req, "alice")
			if rec.Code != c.code {
				t.Fatalf("group resume status = %d, want %d: %s", rec.Code, c.code, rec.Body.String())
			}
			if c.code != http.StatusOK && groups.resumeID != "" {
				t.Fatalf("解析失败不得调用 ResumeGroup（resumeID=%q）", groups.resumeID)
			}
			if c.code == http.StatusOK && (groups.resumeID != "g1" || groups.resumeOwner != "alice" || groups.resumeForce) {
				t.Fatalf("空体恢复入参 = (%q,%t,%q)", groups.resumeID, groups.resumeForce, groups.resumeOwner)
			}
		})
	}
}
