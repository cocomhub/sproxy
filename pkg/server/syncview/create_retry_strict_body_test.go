// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

func newStrictSyncService(t *testing.T) (*Service, *syncmgr.Manager) {
	t.Helper()
	mgr := syncmgr.NewManager(syncmgr.ManagerOptions{
		Remotes: []syncmgr.RemoteConfig{{Name: "r", Kind: syncmgr.RemoteKindVolume, Volume: "v"}},
		Config:  &syncmgr.Config{MaxConcurrent: 1, TaskTTL: time.Hour},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(mgr.Stop)
	svc := &Service{}
	svc.SetDeps(mgr, nil, nil, nil, nil, nil, nil, nil)
	return svc, mgr
}

// TestHandleCreateRetry_StrictBody 同步任务创建/重试请求体必须严格解析：
// 未知字段/尾随 JSON 或垃圾 ⇒ 400（不得创建任务或调用重试）。
func TestHandleCreateRetry_StrictBody(t *testing.T) {
	t.Parallel()
	validCreate := `{"direction":"push","remote":"r","src":"a","dst":"b"}`
	for _, c := range []struct{ name, body string }{
		{"create_unknown_field", `{"direction":"push","remote":"r","src":"a","dst":"b","typo":1}`},
		{"create_trailing_json", validCreate + `{"x":1}`},
		{"create_trailing_garbage", validCreate + `garbage`},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, mgr := newStrictSyncService(t)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/sync/tasks", strings.NewReader(c.body))
			svc.HandleCreateTask(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
			if tasks := mgr.List(""); len(tasks) != 0 {
				t.Fatalf("%s：非法请求体不得创建任务（got %d）", c.name, len(tasks))
			}
		})
	}

	validRetry := `{"files":[]}`
	for _, c := range []struct{ name, body string }{
		{"retry_unknown_field", `{"files":[],"typo":1}`},
		{"retry_trailing_json", validRetry + `{"x":1}`},
		{"retry_trailing_garbage", validRetry + `garbage`},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, mgr := newStrictSyncService(t)
			task, _, err := mgr.CreateTask(syncmgr.CreateRequest{Direction: "push", Remote: "r", Src: "a", Dst: "b"})
			if err != nil {
				t.Fatalf("CreateTask: %v", err)
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/sync/tasks/"+task.ID+"/retry", strings.NewReader(c.body))
			req.SetPathValue("id", task.ID)
			svc.HandleRetryTask(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
		})
	}
}
