// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

// list_filter_test.go 锁定 `GET /api/cloud/tasks?vol=&min_size=&max_size=&unknown_size=` 的服务端过滤。
//
// 背景（2026-12-05）：卷 / 大小筛选此前只在前端已取回的前 200 条里生效（"假筛选"）。
// 服务端必须支持这些条件，并在替身未实现 `TaskQuerier` 时**明确报错**（不假装筛选生效）。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloud"
)

// filterStub 实现 TaskQuerier，记录收到的过滤条件。
type filterStub struct {
	stubTasks
	got     cloud.TaskFilter
	calls   int
	hits    []*cloud.CloudTask
	counts  map[string]int
	total   int
	counted bool
}

func (s *filterStub) QueryTasks(f cloud.TaskFilter, owner string) ([]*cloud.CloudTask, int) {
	s.got = f
	s.calls++
	return s.hits, s.total
}

func (s *filterStub) VolumeCounts(f cloud.TaskFilter, owner string) map[string]int {
	s.counted = true
	return s.counts
}

func TestListTasks_VolumeAndSizeFiltersPushedDown(t *testing.T) {
	t.Parallel()
	stub := &filterStub{
		hits:   []*cloud.CloudTask{{ID: "t1"}},
		total:  7,
		counts: map[string]int{"volA": 3, "__none__": 4},
	}
	svc := New(Deps{Tasks: stub})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cloud/tasks?vol=volA&min_size=1048576&max_size=1073741824&offset=50&limit=25&status=completed&q=abc", nil)

	svc.ListTasks(rec, req, "alice")

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", rec.Code)
	}
	if stub.calls != 1 {
		t.Fatalf("必须走 TaskQuerier（否则筛选只作用于已取回子集）")
	}
	got := stub.got
	if got.Volume != "volA" || got.MinSize != 1048576 || got.MaxSize != 1073741824 ||
		got.Offset != 50 || got.Limit != 25 || got.Status != "completed" || got.Q != "abc" {
		t.Fatalf("过滤条件透传不符：%+v", got)
	}
	var body struct {
		Total        int            `json:"total"`
		VolumeCounts map[string]int `json:"volume_counts"`
	}
	decodeBody(t, rec, &body)
	if body.Total != 7 {
		t.Fatalf("total 应是匹配总数 7，实际 %d", body.Total)
	}
	if !stub.counted || body.VolumeCounts["volA"] != 3 {
		t.Fatalf("必须返回卷计数（真实全量统计），实际 %v", body.VolumeCounts)
	}
}

func TestListTasks_UnknownSizeFlag(t *testing.T) {
	t.Parallel()
	stub := &filterStub{hits: nil, total: 0, counts: map[string]int{}}
	svc := New(Deps{Tasks: stub})
	rec := httptest.NewRecorder()
	svc.ListTasks(rec, httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?unknown_size=1", nil), "alice")
	if !stub.got.UnknownSize {
		t.Fatal("unknown_size=1 必须透传（未知大小是独立筛选项，不能混进区间）")
	}
}

// TestListTasks_FilterWithoutQuerierFailsLoudly：替身未实现 TaskQuerier 时**不得**假装筛选生效。
func TestListTasks_FilterWithoutQuerierFailsLoudly(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Tasks: &stubTasks{}})
	rec := httptest.NewRecorder()
	svc.ListTasks(rec, httptest.NewRequest(http.MethodGet, "/api/cloud/tasks?vol=volA", nil), "alice")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("未实现 TaskQuerier 时应 501（fail-closed），实际 %d", rec.Code)
	}
}

// TestListTasks_NoFiltersKeepsLegacyPath：不带新参数时仍走既有路径（替身零改动）。
func TestListTasks_NoFiltersKeepsLegacyPath(t *testing.T) {
	t.Parallel()
	stub := &stubTasks{listResult: []*cloud.CloudTask{{ID: "t1"}}, listTotal: 1}
	svc := New(Deps{Tasks: stub})
	rec := httptest.NewRecorder()
	svc.ListTasks(rec, httptest.NewRequest(http.MethodGet, "/api/cloud/tasks", nil), "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", rec.Code)
	}
	var body struct {
		VolumeCounts map[string]int `json:"volume_counts"`
	}
	decodeBody(t, rec, &body)
	if body.VolumeCounts != nil {
		t.Fatalf("未实现 TaskQuerier 时不应带 volume_counts（不得用空对象冒充 0）")
	}
}
