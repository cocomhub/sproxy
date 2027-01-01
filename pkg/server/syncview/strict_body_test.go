// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"net/http"
	"testing"
)

// TestSyncJSONEndpoints_StrictBodies 锁定同步任务创建/重试请求体严格解析：未知字段与
// 尾部多余内容不得静默忽略（参数拼错会静默创建错误任务或改变重试范围）。
func TestSyncJSONEndpoints_StrictBodies(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, extra string }{
		{"unknown_field", `,"bogus":1`},
		{"trailing_json", `{"x":1}`},
	}
	for _, tc := range cases {
		t.Run("CreateTask_"+tc.name, func(t *testing.T) {
			t.Parallel()
			svc, _ := newSyncViewFixture(t, nil)
			body := `{"direction":"push","remote":"r1","src":"a.txt","dst":"d1"`
			if tc.name == "unknown_field" {
				body += tc.extra + `}`
			} else {
				body += `}` + tc.extra
			}
			code, out := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", body, "alice")
			if code != http.StatusBadRequest {
				t.Fatalf("CreateTask %s: status=%d want 400 body=%v", tc.name, code, out)
			}
		})
		t.Run("RetryTask_"+tc.name, func(t *testing.T) {
			t.Parallel()
			svc, _ := newSyncViewFixture(t, nil)
			body := `{"files":["a.txt"]`
			if tc.name == "unknown_field" {
				body += tc.extra + `}`
			} else {
				body += `}` + tc.extra
			}
			code, out := do(t, svc.HandleRetryTask, http.MethodPost, "/api/sync/tasks/missing/retry", body, "alice")
			if code != http.StatusBadRequest {
				t.Fatalf("RetryTask %s: status=%d want 400 body=%v", tc.name, code, out)
			}
		})
	}
}
