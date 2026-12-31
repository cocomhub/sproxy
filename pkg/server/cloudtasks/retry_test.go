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

// TestRetryTasks_Handler 锁定 retry 端点语义（2026-11-21）：
// 按 transfer_path 选择重试、回填 retried、并记账业务审计动作 `cloud_task_retry`（R35-b 场景证据）。
func TestRetryTasks_Handler(t *testing.T) {
	t.Parallel()
	tasks := &stubTasks{retryIDs: []string{"t1"}}
	audit := &stubAudit{}
	svc := &Service{deps: Deps{Tasks: tasks, Audit: audit}}
	body := `{"transfer_path":"jav/x/1.mp4","force":true}`
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/retry", strings.NewReader(body))
	rec := httptest.NewRecorder()

	svc.RetryTasks(rec, req, "owner-1")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if tasks.retrySel.TransferPath != "jav/x/1.mp4" || tasks.retrySel.Owner != "owner-1" {
		t.Fatalf("选择器未按请求填充: %+v", tasks.retrySel)
	}
	if !tasks.retryForce {
		t.Fatal("force 未透传")
	}
	if !strings.Contains(rec.Body.String(), `"retried":["t1"]`) {
		t.Fatalf("响应缺少 retried: %s", rec.Body.String())
	}
	if len(audit.calls) != 1 || audit.calls[0].action != "cloud_task_retry" {
		t.Fatalf("必须记录 cloud_task_retry 审计，got %+v", audit.calls)
	}
}

// TestRetryTasks_RejectsEmptySelector 锁定「无条件重试全部任务」必须被拒绝（防误操作）。
func TestRetryTasks_RejectsEmptySelector(t *testing.T) {
	t.Parallel()
	tasks := &stubTasks{}
	svc := &Service{deps: Deps{Tasks: tasks, Audit: &stubAudit{}}}
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/retry", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	svc.RetryTasks(rec, req, "o")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空选择器应 400，got %d", rec.Code)
	}
}

// 编译期：选择器类型来自 pkg/cloud（避免调用侧自造同形结构）。
var _ = cloud.RetrySelector{}

// TestCreateBatchDownload_PassesExpectedChecksum 锁定批量端点**必须透传**期望校验与备选源
// （2026-11-24 实测缺口：CLI submit 走 batch 端点，字段未解析 ⇒ 错误期望值仍判 completed）。
func TestCreateBatchDownload_PassesExpectedChecksum(t *testing.T) {
	t.Parallel()
	tasks := &stubTasks{maxBatch: 10, submitResult: &cloud.CloudTask{ID: "t1", Status: "pending"}, tasks: map[string]*cloud.CloudTask{}}
	svc := &Service{deps: Deps{Tasks: tasks, Audit: &stubAudit{}}}
	body := `{"urls":[{"url":"https://example.com/a.mp4"}],"expected_checksum":"abc","fallback_urls":["https://example.com/b.mp4"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/cloud/download/batch", strings.NewReader(body))
	rec := httptest.NewRecorder()
	svc.CreateBatchDownload(rec, req, "o")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(tasks.submittedParams) != 1 {
		t.Fatalf("应提交 1 个任务，got %d", len(tasks.submittedParams))
	}
	p := tasks.submittedParams[0]
	if p.ExpectedChecksum != "abc" {
		t.Fatalf("expected_checksum 未透传: %+v", p)
	}
	if len(p.FallbackSources) != 1 {
		t.Fatalf("fallback_urls 未透传: %+v", p)
	}
}

// TestRetryTasks_RejectsMalformedRequest 锁定 retry 请求体严格解析与 limit 下界：
// - 未知字段 / 尾部多余 JSON 不得静默忽略（否则拼错字段名会静默变语义）；
// - limit<0 不得被选择器当成 <=0「不限」（一次误传 -1 会批量重试全部匹配任务），必须 400。
func TestRetryTasks_RejectsMalformedRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{"unknown_field", `{"task_id":"t1","bogus_field":1}`},
		{"trailing_json", `{"task_id":"t1"}{"x":1}`},
		{"negative_limit", `{"task_id":"t1","limit":-1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tasks := &stubTasks{retryIDs: []string{"t1"}}
			svc := &Service{deps: Deps{Tasks: tasks, Audit: &stubAudit{}}}
			req := httptest.NewRequest(http.MethodPost, "/api/cloud/tasks/retry", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			svc.RetryTasks(rec, req, "o")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d want 400 body=%s", tc.name, rec.Code, rec.Body.String())
			}
			if tasks.retrySel.TaskID != "" {
				t.Fatalf("%s: 非法请求不得调用 RetryTasks（selector=%+v）", tc.name, tasks.retrySel)
			}
		})
	}
}
