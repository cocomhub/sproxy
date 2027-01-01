// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestListTasks_RejectsInvalidSizeFilters 锁定云任务列表 min_size/max_size 显式非法值 400：
// 旧实现 parseInt64Param 把非整数/负数静默按 0（不过滤）⇒ 用户以为筛选生效却返回未过滤全量。
func TestListTasks_RejectsInvalidSizeFilters(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"/api/cloud/tasks?min_size=abc",
		"/api/cloud/tasks?min_size=-1",
		"/api/cloud/tasks?max_size=abc",
		"/api/cloud/tasks?max_size=-5",
	} {
		stub := &filterStub{hits: nil, total: 0, counts: map[string]int{}}
		svc := New(Deps{Tasks: stub})
		rec := httptest.NewRecorder()
		svc.ListTasks(rec, httptest.NewRequest(http.MethodGet, target, nil), "alice")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d want 400 body=%s", target, rec.Code, rec.Body.String())
		}
		if stub.calls != 0 {
			t.Fatalf("%s: 非法参数不得下发 QueryTasks（假筛选），calls=%d", target, stub.calls)
		}
	}
}
