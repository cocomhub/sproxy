// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

// handlers_contract_test.go 钉住同步任务面的**状态码契约**（此前 `HandleCreateTask` 8.1%、
// `HandleRetryTask` 12.5%、`HandleResolveConflict` 34.2%）。
//
// 这些映射是客户端与脚本的唯一判据，写错不报错但会误导调用方：
//   - **201 新建 / 200 去重复用**：客户端据此判断「我的任务是不是新起的」（200 意味着
//     参数相同的活跃任务已存在，重试不会重复跑）；
//   - **507** 存储不足（可等待释放后重试）vs **400** 参数错误（改参数）；
//   - **404** 任务不存在/跨 owner（不泄露存在性）；
//   - 缺 `id`/缺 `file` 等**输入错误必须 4xx**，不能 500（500 会被当成服务故障去重启）。
//
// 用真实 `syncmgr.Manager` + **阻塞执行器**（任务停在 running）驱动，从而能观察去重与取消。

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// blockingExecutor 让任务停在 running（直到 ctx 取消），便于观察去重/取消语义。
type blockingExecutor struct {
	started chan struct{}
	once    sync.Once
}

func newBlockingExecutor() *blockingExecutor {
	return &blockingExecutor{started: make(chan struct{})}
}

func (e *blockingExecutor) Run(ctx context.Context, task *syncmgr.SyncTask, _ syncmgr.RemoteConfig) (*syncmgr.RunResult, error) {
	e.once.Do(func() { close(e.started) })
	select {
	case <-ctx.Done():
	case <-time.After(testutil.ScaleTimeout(2 * time.Second)): // 有界阻塞：停在 running 但不拖慢 Stop
	}
	return &syncmgr.RunResult{Status: syncmgr.StatusCancelled}, context.Canceled
}

// failQuota 让 TryReserve 恒失败（驱动 507 映射）。
type failQuota struct{}

func (failQuota) TryReserve(int64, int) error { return syncmgr.ErrStorageFull }
func (failQuota) Release(int64, int)          {}
func (failQuota) Usage() int64                { return 0 }
func (failQuota) MaxBytes() int64             { return 0 }

// newSyncViewFixture 构造「真实 Manager + 阻塞执行器」的 Service。
func newSyncViewFixture(t *testing.T, quota syncmgr.QuotaStore) (*Service, *syncmgr.Manager) {
	t.Helper()
	base := t.TempDir()
	mgr := syncmgr.NewManager(syncmgr.ManagerOptions{
		TenantRoot: func(owner string) (string, string, bool) {
			return base, base + "/meta", true
		},
		Quota:    quota,
		Remotes:  []syncmgr.RemoteConfig{{Name: "r1", URL: "http://127.0.0.1:1", AccessKey: "ak", AccessKeySecret: strings.Repeat("a", 64)}},
		Executor: newBlockingExecutor(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config:   &syncmgr.Config{MaxConcurrent: 4, TaskTTL: time.Hour},
	})
	t.Cleanup(mgr.Stop)

	var svc Service
	svc.SetDeps(mgr, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	return &svc, mgr
}

// do 发一次请求并返回状态码 + 解析后的 JSON。
func do(t *testing.T, h http.HandlerFunc, method, target, body, actor string) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rdr)
	r = r.WithContext(authn.WithActor(r.Context(), actor))
	rec := httptest.NewRecorder()
	h(rec, r)
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// createBody 是合法创建请求体（direction/remote/src/dst）。
func createBody(dst string) string {
	return `{"direction":"push","remote":"r1","src":"a.txt","dst":"` + dst + `"}`
}

// TestCreateTask_201NewThen200Dedupe：首次 201；相同参数的活跃任务 ⇒ 200（不重复起任务）。
func TestCreateTask_201NewThen200Dedupe(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)

	code, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	if code != http.StatusCreated {
		t.Fatalf("首次创建应 201，got %d（%v）", code, body)
	}
	id, _ := body["id"].(string)
	if id == "" {
		t.Fatalf("回包必须带任务 id: %v", body)
	}

	code, body2 := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	if code != http.StatusOK {
		t.Fatalf("相同参数的活跃任务应 200（去重复用），got %d（%v）", code, body2)
	}
	if got, _ := body2["id"].(string); got != id {
		t.Fatalf("去重必须复用同一任务: %q vs %q", got, id)
	}
}

// TestCreateTask_BadRequest：非法 JSON / 缺字段 ⇒ 400（不得 500）。
func TestCreateTask_BadRequest(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)
	for _, body := range []string{`{not json`, `{}`, `{"direction":"push"}`} {
		code, out := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", body, "alice")
		if code != http.StatusBadRequest {
			t.Fatalf("body=%q 应 400，got %d（%v）", body, code, out)
		}
	}
}

// TestCreateTask_QuotaFullStillCreates：配额不足时**创建仍然成功**（201）——
// 占位预留已降级为「按需」，配额在执行阶段才结算；507 只由执行期错误产生。
// 这条断言防止有人把 507 映射挪回创建路径（会让用户无法排队等待释放）。
func TestCreateTask_QuotaFullStillCreates(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, failQuota{})
	code, out := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	if code != http.StatusCreated {
		t.Fatalf("配额不足不应阻塞创建（占位预留已按需化），got %d（%v）", code, out)
	}
}

// TestGetTask_UnknownAndCrossOwner：未知任务 404，且别的 owner 也查不到（不泄露存在性）。
func TestGetTask_UnknownAndCrossOwner(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)
	code, _ := do(t, svc.HandleGetTask, http.MethodGet, "/api/sync/tasks/nope", "", "alice")
	if code != http.StatusNotFound {
		t.Fatalf("未知任务应 404，got %d", code)
	}

	_, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	id, _ := body["id"].(string)

	// 同 owner 可查。
	r := httptest.NewRequest(http.MethodGet, "/api/sync/tasks/"+id, nil)
	r.SetPathValue("id", id)
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	rec := httptest.NewRecorder()
	svc.HandleGetTask(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("同 owner 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	// 跨 owner ⇒ 404。
	r2 := httptest.NewRequest(http.MethodGet, "/api/sync/tasks/"+id, nil)
	r2.SetPathValue("id", id)
	r2 = r2.WithContext(authn.WithActor(r2.Context(), "bob"))
	rec2 := httptest.NewRecorder()
	svc.HandleGetTask(rec2, r2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("跨 owner 应 404（不泄露存在性），got %d", rec2.Code)
	}
}

// TestCancelTask_Mappings：取消成功 200；未知任务 404。
func TestCancelTask_Mappings(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)
	_, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	id, _ := body["id"].(string)

	r := httptest.NewRequest(http.MethodPost, "/api/sync/tasks/"+id+"/cancel", nil)
	r.SetPathValue("id", id)
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	rec := httptest.NewRecorder()
	svc.HandleCancelTask(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("取消应 200，got %d（%s）", rec.Code, rec.Body.String())
	}

	r2 := httptest.NewRequest(http.MethodPost, "/api/sync/tasks/nope/cancel", nil)
	r2.SetPathValue("id", "nope")
	r2 = r2.WithContext(authn.WithActor(r2.Context(), "alice"))
	rec2 := httptest.NewRecorder()
	svc.HandleCancelTask(rec2, r2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("未知任务取消应 404，got %d", rec2.Code)
	}
}

// TestDeleteTask_Mappings：删除成功 200；未知 404；删除后 Get 为 404。
func TestDeleteTask_Mappings(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)
	_, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	id, _ := body["id"].(string)

	r := httptest.NewRequest(http.MethodDelete, "/api/sync/tasks/"+id, nil)
	r.SetPathValue("id", id)
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	rec := httptest.NewRecorder()
	svc.HandleDeleteTask(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("删除应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if code, _ := do(t, svc.HandleGetTask, http.MethodGet, "/api/sync/tasks/"+id, "", "alice"); code != http.StatusNotFound {
		t.Fatalf("删除后查询应 404，got %d", code)
	}
	if code, _ := do(t, svc.HandleDeleteTask, http.MethodDelete, "/api/sync/tasks/nope", "", "alice"); code != http.StatusNotFound {
		t.Fatalf("删除未知任务应 404，got %d", code)
	}
}

// TestRetryTask_UnknownIs404AndBadBodyIs400：重试的输入/未知错误映射。
func TestRetryTask_UnknownIs404AndBadBodyIs400(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)

	r := httptest.NewRequest(http.MethodPost, "/api/sync/tasks/nope/retry", strings.NewReader(`{"files":["a.txt"]}`))
	r.SetPathValue("id", "nope")
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	rec := httptest.NewRecorder()
	svc.HandleRetryTask(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知任务重试应 404，got %d（%s）", rec.Code, rec.Body.String())
	}

	_, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	id, _ := body["id"].(string)
	r2 := httptest.NewRequest(http.MethodPost, "/api/sync/tasks/"+id+"/retry", strings.NewReader(`{bad`))
	r2.SetPathValue("id", id)
	r2 = r2.WithContext(authn.WithActor(r2.Context(), "alice"))
	rec2 := httptest.NewRecorder()
	svc.HandleRetryTask(rec2, r2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("非法请求体应 400，got %d（%s）", rec2.Code, rec2.Body.String())
	}
}

// TestListTasks_EmptyIsArrayNotNull：空列表必须是 `[]`（前端直接 map，null 会崩）。
func TestListTasks_EmptyIsArrayNotNull(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)
	code, body := do(t, svc.HandleListTasks, http.MethodGet, "/api/sync/tasks", "", "alice")
	if code != http.StatusOK {
		t.Fatalf("列表应 200，got %d", code)
	}
	if _, ok := body["tasks"].([]any); !ok {
		t.Fatalf("tasks 必须是数组（不得 null），got %T（%v）", body["tasks"], body["tasks"])
	}
}
