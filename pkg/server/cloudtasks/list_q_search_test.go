// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

// list_q_search_test.go 锁定 GET /api/cloud/tasks?q= 的服务端搜索语义。
//
// 缺陷背景（2026-12-05）：v2 任务搜索是前端本地过滤，只覆盖已加载的前 200 条 ⇒ 更早任务
// 搜不到却显示「检索」。handler 必须把 q 下推（可选能力 TaskSearcher）；未实现时回落
// 「全量 + 本地过滤」，绝不静默退化成分页内搜索（那正是假搜索的形态）。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloud"
)

// searchStub 在 stubTasks 之上实现可选能力 TaskSearcher，并记录透传参数。
type searchStub struct {
	stubTasks
	called    bool
	gotQ      string
	gotStatus string
	gotOffset int
	gotLimit  int
	hits      []*cloud.CloudTask
	hitTotal  int
}

func (s *searchStub) SearchTasks(q, status string, offset, limit int, owner string) ([]*cloud.CloudTask, int) {
	s.called = true
	s.gotQ, s.gotStatus, s.gotOffset, s.gotLimit = q, status, offset, limit
	return s.hits, s.hitTotal
}

func TestListTasks_Q_PushedDownToSearcher(t *testing.T) {
	t.Parallel()
	stub := &searchStub{hits: []*cloud.CloudTask{{ID: "hit-1", Filename: "hit-1.mp4"}}, hitTotal: 1}
	svc := New(Deps{Tasks: stub})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?q=alpha&status=failed&offset=2&limit=5", nil)

	svc.ListTasks(rec, req, "alice")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !stub.called {
		t.Fatal("q 非空必须走 TaskSearcher（否则只搜已加载子集 = 假搜索）")
	}
	if stub.gotQ != "alpha" || stub.gotStatus != "failed" || stub.gotOffset != 2 || stub.gotLimit != 5 {
		t.Fatalf("透传参数 = (q=%q status=%q offset=%d limit=%d)",
			stub.gotQ, stub.gotStatus, stub.gotOffset, stub.gotLimit)
	}
	var body struct {
		Tasks []cloud.CloudTask `json:"tasks"`
		Total int               `json:"total"`
	}
	decodeBody(t, rec, &body)
	if body.Total != 1 || len(body.Tasks) != 1 {
		t.Fatalf("响应 = total:%d tasks:%d", body.Total, len(body.Tasks))
	}
}

func TestListTasks_Q_EmptyDoesNotSearch(t *testing.T) {
	t.Parallel()
	stub := &searchStub{}
	svc := New(Deps{Tasks: stub})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks", nil)

	svc.ListTasks(rec, req, "alice")

	if stub.called {
		t.Fatal("q 为空时不得走搜索（保持既有列表语义）")
	}
}

// TestListTasks_Q_FallbackFiltersWholeSet：替身未实现 TaskSearcher 时必须**全量过滤**，
// 而不是「先分页再过滤」—— 后者会让排在后面的命中永远搜不到。
func TestListTasks_Q_FallbackFiltersWholeSet(t *testing.T) {
	t.Parallel()
	all := make([]*cloud.CloudTask, 0, 21)
	for i := 0; i < 20; i++ {
		all = append(all, &cloud.CloudTask{ID: "noise-" + string(rune('a'+i%26)), Filename: "noise.mp4"})
	}
	all = append(all, &cloud.CloudTask{ID: "target-1", Filename: "Needle-Report.mp4"})
	stub := &stubTasks{listResult: all, listTotal: len(all)}
	svc := New(Deps{Tasks: stub})
	rec := httptest.NewRecorder()
	// limit=5：命中项排在最后，分页内搜索必然搜不到。
	req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?q=needle&limit=5", nil)

	svc.ListTasks(rec, req, "alice")

	var body struct {
		Tasks []cloud.CloudTask `json:"tasks"`
		Total int               `json:"total"`
	}
	decodeBody(t, rec, &body)
	if body.Total != 1 || len(body.Tasks) != 1 || body.Tasks[0].ID != "target-1" {
		t.Fatalf("必须命中排在后面的目标（total=%d tasks=%d）—— 否则就是「分页内搜索」的假搜索",
			body.Total, len(body.Tasks))
	}
}
