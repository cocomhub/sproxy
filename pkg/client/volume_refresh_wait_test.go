// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

// volume_refresh_wait_test.go 钉住「异步刷新 + 轮询」（2026-12-05）：
// 大卷同步刷新会被客户端超时误判为失败 ⇒ 客户端必须走 202 + 状态轮询，并在最终失败时如实报错。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestRefreshVolumeAndWait_PollsUntilDone 运行中 → 完成，轮询次数符合预期且返回成功。
func TestRefreshVolumeAndWait_PollsUntilDone(t *testing.T) {
	t.Parallel()
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/volumes/refresh" {
			if r.URL.Query().Get("async") != "true" {
				t.Errorf("必须带 async=true（否则同步阻塞会被超时误判）")
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "message": "已开始"})
			return
		}
		polls++
		running := polls < 3 // 前两次运行中
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true, "volume": "ext", "running": running,
			"message": "卷索引已重建: ext", "status_code": 200,
		})
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL)
	if err := c.RefreshVolumeAndWait(context.Background(), "ext", time.Millisecond); err != nil {
		t.Fatalf("应成功：%v", err)
	}
	if polls != 3 {
		t.Fatalf("应轮询 3 次（2 次运行中 + 1 次完成），实际 %d", polls)
	}
}

// TestRefreshVolumeAndWait_FinalFailurePropagates 最终失败 ⇒ 返回错误（绝不谎报成功）。
func TestRefreshVolumeAndWait_FinalFailurePropagates(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/volumes/refresh" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"success":true,"message":"已开始"}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"volume":"ext","running":false,
			"message":"索引重建失败: 后端不可用","status_code":500}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL)
	err := c.RefreshVolumeAndWait(context.Background(), "ext", time.Millisecond)
	if err == nil {
		t.Fatal("最终 500 必须返回错误")
	}
}

// TestRefreshVolumeAndWait_ContextCanceled 客户端取消 ⇒ 及时返回（不无限等待）。
func TestRefreshVolumeAndWait_ContextCanceled(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/volumes/refresh" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"running":true}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := c.RefreshVolumeAndWait(ctx, "ext", 5*time.Millisecond); err == nil {
		t.Fatal("ctx 超时必须返回错误")
	}
}

// TestRefreshVolumeAndWait_ReportsPhases 回调收到阶段变化（scanning → swapping → 完成）。
func TestRefreshVolumeAndWait_ReportsPhases(t *testing.T) {
	t.Parallel()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/volumes/refresh" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		n++
		phase, running := "scanning", true
		switch n {
		case 2:
			phase, running = "swapping", true
		case 3:
			phase, running = "", false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true, "volume": "ext", "running": running, "phase": phase,
			"message": "ok", "status_code": 200,
		})
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL)
	var got []string
	if err := c.RefreshVolumeAndWaitWithProgress(context.Background(), "ext", time.Millisecond,
		func(st RefreshVolumeStatus) { got = append(got, st.Phase) }); err != nil {
		t.Fatalf("应成功：%v", err)
	}
	if len(got) != 3 || got[0] != "scanning" || got[1] != "swapping" || got[2] != "" {
		t.Fatalf("回调相位序列错误：%v", got)
	}
}
