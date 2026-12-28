// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

func TestCloudListCmd_UseAndArgs(t *testing.T) {
	t.Parallel()
	cmd := NewCmdCloudList(clientfactory.NewMock(nil, nil), cli.IOStreams{}, nil)
	if cmd.Use != "list" {
		t.Fatalf("expected Use 'list', got %q", cmd.Use)
	}
	if cmd.Args == nil {
		t.Fatal("expected Args to be set")
	}
}

func TestCloudListCmd_ListTasks(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/tasks" && r.Method == http.MethodGet {
			tasks := []map[string]any{
				{"id": "task-1", "url": "https://example.com/a.zip", "filename": "a.zip", "status": "completed", "total_size": 1000},
				{"id": "task-2", "url": "https://example.com/b.zip", "filename": "b.zip", "status": "downloading", "total_size": 5000, "downloaded": 2000},
				{"id": "task-3", "url": "https://example.com/c.zip", "filename": "c.zip", "status": "pending", "total_size": 2000},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"tasks": tasks, "total": len(tasks)})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "task-1") {
		t.Fatalf("expected output to contain task-1, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "task-2") {
		t.Fatalf("expected output to contain task-2, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "task-3") {
		t.Fatalf("expected output to contain task-3, got: %s", buf.String())
	}
}

// TestCloudListCmd_DamagedTextMark：文本面必须把 damaged 与 completed 区分——
// damaged 任务（内容损坏/重下）不应被当可靠成功渲染（JSON 输出带 integrity_status，
// 文本格式须追加 damaged 标记）。
func TestCloudListCmd_DamagedTextMark(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/tasks" && r.Method == http.MethodGet {
			tasks := []map[string]any{
				{"id": "ok-1", "url": "https://example.com/ok.zip", "filename": "ok.zip", "status": "completed", "total_size": 1000},
				{"id": "bad-2", "url": "https://example.com/bad.zip", "filename": "bad.zip", "status": "completed", "total_size": 1000, "integrity_status": "damaged"},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"tasks": tasks, "total": len(tasks)})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	lines := strings.Split(buf.String(), "\n")
	var okLine, badLine string
	for _, ln := range lines {
		if strings.Contains(ln, "ok.zip") {
			okLine = ln
		}
		if strings.Contains(ln, "bad-2") {
			badLine = ln
		}
	}
	if okLine == "" || badLine == "" {
		t.Fatalf("输出缺少任务行，got: %s", buf.String())
	}
	if strings.Contains(okLine, "damaged") {
		t.Fatalf("正常任务不应带 damaged 标记，got line: %q", okLine)
	}
	if !strings.Contains(badLine, "completed (damaged)") {
		t.Fatalf("damaged 任务文本面应带 (damaged) 标记，got line: %q", badLine)
	}
}

func TestCloudListCmd_EmptyList(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"tasks": []cloudTaskInfo{}, "total": 0})
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "暂无云端下载任务") {
		t.Fatalf("expected '暂无云端下载任务', got: %q", buf.String())
	}
}

func TestCloudListCmd_JSONOutput(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"tasks": []cloudTaskInfo{
			{ID: "task-1", URL: "https://example.com/f.zip", Filename: "f.zip", Status: "completed"},
		}, "total": 1})
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	root := &cobra.Command{}
	root.PersistentFlags().Bool("json", false, "")
	root.PersistentFlags().String("server", "", "")
	root.PersistentFlags().String("access-key", "", "")
	root.PersistentFlags().String("access-key-secret", "", "")
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	root.AddCommand(cmd)
	root.SetArgs([]string{"list", "--json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "task-1") {
		t.Fatalf("expected output with task-1, got: %s", buf.String())
	}
}

func TestCloudListCmd_StatusFilter(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := r.URL.Query().Get("status")
		if status != "completed" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "expected status=completed"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"tasks": []cloudTaskInfo{
			{ID: "task-completed", Status: "completed"},
		}, "total": 1})
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"--status", "completed"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "task-completed") {
		t.Fatalf("expected output to contain task-completed, got: %s", buf.String())
	}
}

func TestCloudListCmd_ServerError(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("server error"))
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

// TestCloudListCmd_DamagedStatusFilter 验证 --status damaged 透传给服务端（服务端
// ListTasks 按 IntegrityStatus==damaged 过滤）并展示 damaged 任务。
func TestCloudListCmd_DamagedStatusFilter(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := r.URL.Query().Get("status")
		if status != "damaged" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "expected status=damaged"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"tasks": []cloudTaskInfo{
			{ID: "task-dmg", Filename: "bad.png", Status: "completed", IntegrityStatus: "damaged"},
		}, "total": 1})
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"--status", "damaged"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if !strings.Contains(buf.String(), "task-dmg") {
		t.Fatalf("expected output to contain task-dmg, got: %s", buf.String())
	}
}

// TestCloudListCmd_RejectsInvalidPagingFlags 锁定负数分页参数必须报错而非静默忽略：
// 旧实现 --limit -1 / --offset -2 被 client 当「未设置」直接丢弃（返回全量/不偏移）。
func TestCloudListCmd_RejectsInvalidPagingFlags(t *testing.T) {
	t.Parallel()
	calls := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[],"total":0}`))
	}))
	defer mock.Close()
	factory := clientfactory.NewMock(client.NewFileClient(mock.URL), nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--limit", "-1"}, "--limit"},
		{[]string{"--offset", "-2"}, "--offset"},
	} {
		cmd := NewCmdCloudList(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
		cmd.SetArgs(tc.args)
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("args=%v 应报错并提及 %s, got %v", tc.args, tc.want, err)
		}
	}
	if calls != 0 {
		t.Fatalf("非法分页参数不应发起请求, calls=%d", calls)
	}
}

// TestCloudListCmd_RejectsNonPositiveWatchInterval 锁定 `--watch --interval <=0` 显式开启时报错
// （此前静默回落 5s）。
func TestCloudListCmd_RejectsNonPositiveWatchInterval(t *testing.T) {
	t.Parallel()
	factory := clientfactory.NewMock(client.NewFileClient("http://127.0.0.1:1"), nil)
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"--watch", "--interval", "0s"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--interval") {
		t.Fatalf("--watch --interval 0s 应报错, got %v", err)
	}
}

// TestCloudListCmd_WatchHonorsPagingFlags 锁定 --watch 不得静默忽略 --offset/--limit：
// 旧实现 watch 恒以 (-1,0) 拉全量。用第二次请求返回 500 让 watch 循环确定性退出。
func TestCloudListCmd_WatchHonorsPagingFlags(t *testing.T) {
	t.Parallel()
	firstQuery := make(chan string, 1)
	n := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			firstQuery <- r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tasks":[{"id":"t1","status":"pending"}],"total":5}`))
			return
		}
		http.Error(w, "stop", http.StatusInternalServerError)
	}))
	defer mock.Close()
	factory := clientfactory.NewMock(client.NewFileClient(mock.URL), nil)
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"--watch", "--offset", "0", "--limit", "2", "--interval", "1ms"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("第二次请求 500 应返回错误以退出 watch")
	}
	q := <-firstQuery
	if !strings.Contains(q, "limit=2") || !strings.Contains(q, "offset=0") {
		t.Fatalf("--watch 首请求应透传 limit=2&offset=0, got query=%q", q)
	}
}

// TestCloudListCmd_WatchIntervalFallbackWhenDefault 确认未显式设置 --interval 时不报错（默认 5s）；
// 只用非法 interval 显式设置才拒。此用例只校验 --watch 到达 watch 路径前不因默认值报错：
// 直接用小间隔验证请求发出即可。
func TestCloudListCmd_WatchDefaultIntervalAccepted(t *testing.T) {
	t.Parallel()
	hit := make(chan struct{}, 1)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hit <- struct{}{}:
		default:
		}
		http.Error(w, "stop", http.StatusInternalServerError)
	}))
	defer mock.Close()
	factory := clientfactory.NewMock(client.NewFileClient(mock.URL), nil)
	cmd := NewCmdCloudList(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"--watch"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("500 应返回错误")
	}
	select {
	case <-hit:
	default:
		t.Fatal("--watch 默认 interval 应发起请求（不得被误判非法）")
	}
}
