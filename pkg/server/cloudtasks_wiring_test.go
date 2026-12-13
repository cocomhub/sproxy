// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// TestCloudTasksAdapter_SubmitReturnsSnapshot 锁定「提交返回快照」：
// HTTP 层解锁后序列化响应，若返回活对象会与下载 goroutine 的字段改写并发（DATA RACE）。
func TestCloudTasksAdapter_SubmitReturnsSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1<<20, nil, testLogger())
	cfg := &cloud.CloudDownloadConfig{
		SyncThreshold: 20 << 20, MaxConcurrent: 1,
		TaskTTL: 24 * time.Hour, FailedTaskTTL: time.Hour,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	adapter := &cloudTasksAdapter{h: &Handlers{cloudMgr: mgr}}

	// **本地下载源**（不再外连 example.com）：本用例断言的是「返回快照」，
	// 与下载内容/可达性无关；外连会让每例额外等 DNS/TLS/超时（并让离线环境行为不同）。
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "16")
		_, _ = w.Write([]byte("adapter-payload!"))
	}))
	t.Cleanup(src.Close)
	task, err := adapter.SubmitAndStart("url", src.URL+"/s/EXAMPLE-ADAPTER-1", "a.bin", 1024,
		context.Background(), "", cloud.TaskParams{Save: true})
	if err != nil {
		t.Fatalf("SubmitAndStart: %v", err)
	}
	// 返回的对象必须是快照：修改它不应影响管理器内的任务。
	task.Status = "mutated-by-test"
	live, ok := mgr.SnapshotTask(task.ID, "")
	if !ok {
		t.Fatal("任务应存在")
	}
	if live.Status == "mutated-by-test" {
		t.Fatal("返回的应是快照（修改不应影响管理器内任务）")
	}
}
