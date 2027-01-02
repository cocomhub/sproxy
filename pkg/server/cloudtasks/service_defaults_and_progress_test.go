// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

// service_defaults_and_progress_test.go 补齐：
//   - New(Deps) 未注入 Audit 时的默认空实现（回归：多个 handler 直接 s.deps.Audit.Record，
//     未注入 Audit 时动作/取消/删除路径 nil 接口调用 panic）；
//   - GetTaskProgress（0%）：404 / since 非法 400 / 正常 200 响应形状；
//   - parseTaskAction（0%）：非法动作、retry_from_url 缺 url / 不安全 URL / 合法 URL；
//   - Routes（0%）：20 条路由形状/Mutating/Handler 绑定；
//   - ApplyTaskAction / ApplyTaskActionsBatch 校验与未实现/逐项失败分支。

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// plainTasks 仅实现 Tasks（不实现可选 TaskActioner），用于 501 分支。
type plainTasks struct{ Tasks }

func actionReq(method, target, id, body string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	if id != "" {
		r.SetPathValue("id", id)
	}
	return r
}

// TestNew_NilAuditDefaultsAndHandlersNoPanic 锁定 Audit 未注入时动作/取消/删除端点不 panic。
func TestNew_NilAuditDefaultsAndHandlersNoPanic(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Tasks: &stubTasks{}})
	if svc.deps.Audit == nil {
		t.Fatal("New 未注入 Audit 时应回落空实现")
	}

	// 取消成功 / 失败（错误路径同样写审计）。
	rec := httptest.NewRecorder()
	svc.CancelTask(rec, actionReq(http.MethodPost, "/api/cloud/tasks/t1/cancel", "t1", ""), "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("取消成功应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	svcErr := New(Deps{Tasks: &stubTasks{cancelErr: cloud.ErrTaskNotFound}})
	rec = httptest.NewRecorder()
	svcErr.CancelTask(rec, actionReq(http.MethodPost, "/api/cloud/tasks/t1/cancel", "t1", ""), "alice")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("取消失败应 404，got %d", rec.Code)
	}

	// 删除成功（删除前拍快照 + 审计）。
	tasks := &stubTasks{tasks: map[string]*cloud.CloudTask{
		"t1": {ID: "t1", Filename: "a.mp4", Status: "completed"},
	}}
	svcDel := New(Deps{Tasks: tasks})
	rec = httptest.NewRecorder()
	svcDel.DeleteTask(rec, actionReq(http.MethodDelete, "/api/cloud/tasks/t1", "t1", ""), "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("删除成功应 200，got %d body=%s", rec.Code, rec.Body.String())
	}

	// 动作成功 / 失败（成功与错误审计路径）。
	svcAct := New(Deps{Tasks: &stubTasks{}})
	rec = httptest.NewRecorder()
	svcAct.ApplyTaskAction(rec, actionReq(http.MethodPost, "/api/cloud/tasks/t1/actions", "t1", `{"action":"retry_download"}`), "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("动作成功应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	svcActErr := New(Deps{Tasks: &stubTasks{actionErr: cloud.ErrTaskNotFound}})
	rec = httptest.NewRecorder()
	svcActErr.ApplyTaskAction(rec, actionReq(http.MethodPost, "/api/cloud/tasks/t1/actions", "t1", `{"action":"retry_download"}`), "alice")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("动作任务不存在应 404，got %d body=%s", rec.Code, rec.Body.String())
	}

	// 批量成功 / 逐项失败（均写审计）。
	svcBatch := New(Deps{Tasks: &stubTasks{}})
	rec = httptest.NewRecorder()
	svcBatch.ApplyTaskActionsBatch(rec, actionReq(http.MethodPost, "/api/cloud/tasks/actions/batch", "", `{"action":"retry_download","ids":["t1"]}`), "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("批量动作应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var batchResp struct {
		Success   bool `json:"success"`
		Succeeded int  `json:"succeeded"`
		Failed    int  `json:"failed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &batchResp); err != nil {
		t.Fatalf("批量响应非 JSON: %v", err)
	}
	if !batchResp.Success || batchResp.Succeeded != 1 || batchResp.Failed != 0 {
		t.Fatalf("批量成功计数不符: %+v", batchResp)
	}
	svcBatchErr := New(Deps{Tasks: &stubTasks{actionErr: errors.New("boom")}})
	rec = httptest.NewRecorder()
	svcBatchErr.ApplyTaskActionsBatch(rec, actionReq(http.MethodPost, "/api/cloud/tasks/actions/batch", "", `{"action":"retry_download","ids":["t1","t2"]}`), "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("批量逐项失败仍应 200，got %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &batchResp); err != nil {
		t.Fatalf("批量失败响应非 JSON: %v", err)
	}
	if batchResp.Success || batchResp.Failed != 2 || batchResp.Succeeded != 0 {
		t.Fatalf("批量失败计数不符: %+v", batchResp)
	}
}

// TestGetTaskProgress_Branches 覆盖进度端点的 404/400/200 与增量 since 参数。
func TestGetTaskProgress_Branches(t *testing.T) {
	t.Parallel()
	tasks := &stubTasks{tasks: map[string]*cloud.CloudTask{
		"t1": {ID: "t1", Status: "downloading"},
	}}
	svc := New(Deps{Tasks: tasks})

	rec := httptest.NewRecorder()
	svc.GetTaskProgress(rec, actionReq(http.MethodGet, "/api/cloud/tasks/ghost/progress", "ghost", ""), "alice")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在任务应 404，got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	svc.GetTaskProgress(rec, actionReq(http.MethodGet, "/api/cloud/tasks/t1/progress?since=abc", "t1", ""), "alice")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid since") {
		t.Fatalf("非法 since 应 400，got %d body=%s", rec.Code, rec.Body.String())
	}

	for _, q := range []string{"", "?since=100"} {
		rec = httptest.NewRecorder()
		svc.GetTaskProgress(rec, actionReq(http.MethodGet, "/api/cloud/tasks/t1/progress"+q, "t1", ""), "alice")
		if rec.Code != http.StatusOK {
			t.Fatalf("since=%s 应 200，got %d body=%s", q, rec.Code, rec.Body.String())
		}
		var body struct {
			TaskID   string `json:"task_id"`
			Status   string `json:"status"`
			Capacity int    `json:"capacity"`
			Now      int64  `json:"now"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("进度响应非 JSON: %v body=%s", err, rec.Body.String())
		}
		if body.TaskID != "t1" || body.Status != string("downloading") || body.Capacity != 240 || body.Now <= 0 {
			t.Fatalf("进度响应形状不符: %+v", body)
		}
	}
}

// TestParseTaskAction_Branches 覆盖动作解析与 retry_from_url URL 校验。
func TestParseTaskAction_Branches(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Tasks: &stubTasks{allowPrivate: false}})

	if _, _, err := svc.parseTaskAction("no-such-action", ""); err == nil {
		t.Fatal("未知动作应报错")
	}
	action, url, err := svc.parseTaskAction(string(cloud.TaskActionRetryDownload), "https://ignored.example/x")
	if err != nil || action != cloud.TaskActionRetryDownload || url != "" {
		t.Fatalf("非 retry_from_url 应清空 url: %q %q %v", action, url, err)
	}
	if _, _, perr := svc.parseTaskAction(string(cloud.TaskActionRetryFromURL), ""); perr == nil || !strings.Contains(perr.Error(), "需要提供 url") {
		t.Fatalf("retry_from_url 缺 url 应报错，got %v", perr)
	}
	if _, _, perr := svc.parseTaskAction(string(cloud.TaskActionRetryFromURL), "not-a-url"); perr == nil || !strings.Contains(perr.Error(), "unsafe URL") {
		t.Fatalf("retry_from_url 不安全 URL 应报错，got %v", perr)
	}
	action, url, err = svc.parseTaskAction(string(cloud.TaskActionRetryFromURL), "https://example.com/a.mp4")
	if err != nil || action != cloud.TaskActionRetryFromURL || url == "" {
		t.Fatalf("retry_from_url 合法 URL 应通过: %q %q %v", action, url, err)
	}
}

// TestRoutes_Shape 锁定路由表数量/字段/唯一性与 Handler 绑定。
func TestRoutes_Shape(t *testing.T) {
	t.Parallel()
	if RoutePrefix != "/api/cloud" {
		t.Fatalf("RoutePrefix = %q", RoutePrefix)
	}
	routes := Routes()
	if len(routes) != 20 {
		t.Fatalf("应声明 20 条路由，got %d", len(routes))
	}
	seen := map[string]bool{}
	progressFound := false
	for _, rt := range routes {
		if rt.Method == "" || !strings.HasPrefix(rt.Path, "/") {
			t.Fatalf("路由字段不完整: %+v", rt)
		}
		if rt.H == nil {
			t.Fatalf("路由 %s %s handler 不应为 nil", rt.Method, rt.Path)
		}
		if rt.Server != router.ClassAuth || rt.Local != router.ClassTunnel {
			t.Fatalf("路由 %s %s 分类不符: server=%v local=%v", rt.Method, rt.Path, rt.Server, rt.Local)
		}
		key := rt.Method + " " + rt.Path
		if seen[key] {
			t.Fatalf("重复路由: %s", key)
		}
		seen[key] = true
		if rt.Method == http.MethodGet && rt.Path == "/tasks/{id}/progress" {
			progressFound = true
			if rt.Mutating {
				t.Fatal("progress 只读路由不应标 Mutating")
			}
		}
	}
	if !progressFound {
		t.Fatal("缺少 GET /tasks/{id}/progress 路由")
	}
	// 只读路由（GET）不得标 Mutating；写操作必须标 Mutating。
	for _, rt := range routes {
		if (rt.Method == http.MethodGet) == rt.Mutating {
			t.Fatalf("路由 %s %s Mutating 标记与只读语义不符", rt.Method, rt.Path)
		}
	}
}

// TestApplyTaskActionAndBatch_ValidationAndNotImplemented 覆盖严格请求体/边界/未实现分支。
func TestApplyTaskActionAndBatch_ValidationAndNotImplemented(t *testing.T) {
	t.Parallel()
	// 未实现 TaskActioner ⇒ 501（动作校验通过后）。
	svcNoAct := New(Deps{Tasks: plainTasks{}})
	rec := httptest.NewRecorder()
	svcNoAct.ApplyTaskAction(rec, actionReq(http.MethodPost, "/api/cloud/tasks/t1/actions", "t1", `{"action":"retry_download"}`), "alice")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("未实现 TaskActioner 应 501，got %d body=%s", rec.Code, rec.Body.String())
	}

	svc := New(Deps{Tasks: &stubTasks{}})
	// 未知字段 / 尾部多余内容 ⇒ 400。
	for _, body := range []string{
		`{"action":"retry_download","extra":1}`,
		`{"action":"retry_download"}{"x":1}`,
		`{bad json`,
	} {
		rec = httptest.NewRecorder()
		svc.ApplyTaskAction(rec, actionReq(http.MethodPost, "/api/cloud/tasks/t1/actions", "t1", body), "alice")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("严格体 %q 应 400，got %d", body, rec.Code)
		}
	}
	// 非法动作 ⇒ 400。
	rec = httptest.NewRecorder()
	svc.ApplyTaskAction(rec, actionReq(http.MethodPost, "/api/cloud/tasks/t1/actions", "t1", `{"action":"nope"}`), "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法动作应 400，got %d", rec.Code)
	}

	// 批量边界：空 ids / 超过 50 个 ⇒ 400；非法动作 ⇒ 400；未实现 ⇒ 501。
	rec = httptest.NewRecorder()
	svc.ApplyTaskActionsBatch(rec, actionReq(http.MethodPost, "/api/cloud/tasks/actions/batch", "", `{"action":"retry_download","ids":[]}`), "alice")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "ids 不能为空") {
		t.Fatalf("空 ids 应 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	ids := make([]string, 51)
	for i := range ids {
		ids[i] = "t"
	}
	bigBody, _ := json.Marshal(map[string]any{"action": "retry_download", "ids": ids})
	rec = httptest.NewRecorder()
	svc.ApplyTaskActionsBatch(rec, actionReq(http.MethodPost, "/api/cloud/tasks/actions/batch", "", string(bigBody)), "alice")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "单次最多 50 个任务") {
		t.Fatalf("超上限 ids 应 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	svc.ApplyTaskActionsBatch(rec, actionReq(http.MethodPost, "/api/cloud/tasks/actions/batch", "", `{"action":"nope","ids":["t1"]}`), "alice")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("批量非法动作应 400，got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	svcNoAct.ApplyTaskActionsBatch(rec, actionReq(http.MethodPost, "/api/cloud/tasks/actions/batch", "", `{"action":"retry_download","ids":["t1"]}`), "alice")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("批量未实现应 501，got %d", rec.Code)
	}
}
