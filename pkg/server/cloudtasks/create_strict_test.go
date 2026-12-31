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

// TestCreateEndpoints_StrictRequestBody 锁定云端下载任务创建三入口（单条/批量/组）请求体严格解析：
// 未知字段（如拼错 transfer/file 等关键参数）与尾部多余 JSON 不得静默忽略（旧实现 200 并创建任务）。
func TestCreateEndpoints_StrictRequestBody(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(t *testing.T, body string) (code int, submitted int)
	}{
		{
			name: "single",
			run: func(t *testing.T, body string) (int, int) {
				t.Helper()
				tasks := &stubTasks{
					submitResult: &cloud.CloudTask{ID: "t1"},
					tasks:        map[string]*cloud.CloudTask{"t1": {ID: "t1", Owner: "alice"}},
				}
				svc := New(Deps{Tasks: tasks, Audit: &stubAudit{}})
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/cloud/download", strings.NewReader(body))
				svc.CreateDownload(rec, req, "alice")
				return rec.Code, len(tasks.submittedURLs)
			},
		},
		{
			name: "batch",
			run: func(t *testing.T, body string) (int, int) {
				t.Helper()
				tasks := &stubTasks{
					maxBatch:     10,
					submitResult: &cloud.CloudTask{ID: "t1"},
					tasks:        map[string]*cloud.CloudTask{"t1": {ID: "t1", Owner: "alice"}},
				}
				svc := New(Deps{Tasks: tasks, Audit: &stubAudit{}})
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/cloud/download/batch", strings.NewReader(body))
				svc.CreateBatchDownload(rec, req, "alice")
				return rec.Code, len(tasks.submittedURLs)
			},
		},
		{
			name: "group",
			run: func(t *testing.T, body string) (int, int) {
				t.Helper()
				g := &cloud.CloudTaskGroup{ID: "g1", Owner: "alice"}
				groups := &stubGroups{submitResult: g, groups: map[string]*cloud.CloudTaskGroup{"g1": g}}
				svc := New(Deps{Groups: groups, Audit: &stubAudit{}})
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/cloud/groups", strings.NewReader(body))
				svc.CreateGroup(rec, req, "alice")
				return rec.Code, len(groups.submittedURLs)
			},
		},
	}
	valid := map[string]string{
		"single": `{"url":"https://example.org/s/E"}`,
		"batch":  `{"urls":[{"url":"https://example.org/s/E"}]}`,
		"group":  `{"name":"g1","urls":[{"url":"https://example.org/s/E"}]}`,
	}
	for _, tc := range cases {
		for _, variant := range []struct {
			name string
			body string
		}{
			{"unknown_field", strings.TrimSuffix(valid[tc.name], "}") + `,"bogus":1}`},
			{"trailing_json", valid[tc.name] + `{"x":1}`},
		} {
			t.Run(tc.name+"_"+variant.name, func(t *testing.T) {
				code, submitted := tc.run(t, variant.body)
				if code != http.StatusBadRequest {
					t.Fatalf("%s/%s: status=%d want 400", tc.name, variant.name, code)
				}
				if submitted != 0 {
					t.Fatalf("%s/%s: 非法请求不得提交任务（submitted=%d）", tc.name, variant.name, submitted)
				}
			})
		}
	}
}
