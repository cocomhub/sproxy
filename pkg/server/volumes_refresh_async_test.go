// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volumes_refresh_async_test.go 钉住「大卷刷新异步化」（2026-12-05）。
//
// 生产背景：1451 容器的全量重扫 > 5 分钟，同步 HTTP 被客户端超时误判为失败，审计也不落。
// 要求：202 立即返回 + 状态可轮询 + 同卷单飞 + 最终结果/审计与同步路径一致。

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// blockingIndexRefresher 是**可阻塞**的索引重建替身（channel 控制完成时机，不用 sleep）。
type blockingIndexRefresher struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingIndexRefresher) FS() syncpkg.FS { return nil }
func (b *blockingIndexRefresher) Close() error   { return nil }
func (b *blockingIndexRefresher) RefreshIndex(ctx context.Context) error {
	close(b.started)
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newAsyncRefreshHandlers(t *testing.T, be registry.ExternalBackend) *Handlers {
	t.Helper()
	h := newSettingsTestHandlers(t, "ext", be)
	attachTestAudit(t, h)
	return h
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("响应不是合法 JSON: %v body=%s", err, rec.Body.String())
	}
	return m
}

// TestRefreshAsync_202ThenStatus 异步回 202；轮询到完成后给出与同步路径一致的成功文案。
func TestRefreshAsync_202ThenStatus(t *testing.T) {
	t.Parallel()
	be := &blockingIndexRefresher{started: make(chan struct{}), release: make(chan struct{})}
	h := newAsyncRefreshHandlers(t, be)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/refresh?volume=ext&async=true", nil).
		WithContext(settingsCtx("boss", "admin"))
	if !h.refreshAsyncRequested(req, "ext") {
		t.Fatal("async=true 且外部卷必须走异步")
	}
	h.refreshVolumeAsync(rec, req, "ext")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("异步刷新必须立即 202，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	<-be.started // 后台确实启动了（不是假装成功）

	// 运行中：running=true
	srec := httptest.NewRecorder()
	h.refreshVolumeStatusHandler(srec, httptest.NewRequest(http.MethodGet, "/api/volumes/refresh/status?volume=ext", nil).
		WithContext(settingsCtx("boss", "admin")))
	if got := decodeBody(t, srec)["running"]; got != true {
		t.Fatalf("运行中 running 应为 true：%v", decodeBody(t, srec))
	}

	close(be.release)
	if !h.volumeRefreshJobFor("ext").waitDone(5 * time.Second) {
		t.Fatal("后台任务未在 5s 内结束")
	}

	srec2 := httptest.NewRecorder()
	h.refreshVolumeStatusHandler(srec2, httptest.NewRequest(http.MethodGet, "/api/volumes/refresh/status?volume=ext", nil).
		WithContext(settingsCtx("boss", "admin")))
	body := decodeBody(t, srec2)
	if body["running"] != false {
		t.Fatalf("完成后 running 必须 false：%v", body)
	}
	msg, _ := body["message"].(string)
	if !bytes.Contains([]byte(msg), []byte("索引已重建")) {
		t.Fatalf("完成文案应与同步路径一致（含「索引已重建」）：%q", msg)
	}
	if body["status_code"] != float64(http.StatusOK) {
		t.Fatalf("最终 status_code 应为 200：%v", body["status_code"])
	}
}

// TestRefreshAsync_SingleFlight 同卷运行中重复 POST ⇒ 不并发重扫（仍 202，结果只有一份）。
func TestRefreshAsync_SingleFlight(t *testing.T) {
	t.Parallel()
	be := &blockingIndexRefresher{started: make(chan struct{}), release: make(chan struct{})}
	h := newAsyncRefreshHandlers(t, be)

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		h.refreshVolumeAsync(rec, httptest.NewRequest(http.MethodPost, "/api/volumes/refresh?volume=ext&async=true", nil).
			WithContext(settingsCtx("boss", "admin")), "ext")
		if rec.Code != http.StatusAccepted {
			t.Fatalf("第 %d 次 POST 应 202：%d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	<-be.started
	close(be.release)
	if !h.volumeRefreshJobFor("ext").waitDone(5 * time.Second) {
		t.Fatal("后台任务未结束")
	}
}

// TestRefreshAsync_SyncPathUnchanged 不带 async 仍是同步 200（向后兼容）。
func TestRefreshAsync_SyncPathUnchanged(t *testing.T) {
	t.Parallel()
	be := &blockingIndexRefresher{started: make(chan struct{}), release: make(chan struct{})}
	close(be.release)
	h := newAsyncRefreshHandlers(t, be)

	req := httptest.NewRequest(http.MethodPost, "/api/volumes/refresh?volume=ext", nil)
	if h.refreshAsyncRequested(req, "ext") {
		t.Fatal("未显式 async=true 必须保持同步（向后兼容）")
	}
	rec := httptest.NewRecorder()
	h.refreshExternalVolume(rec, req.WithContext(settingsCtx("boss", "admin")), "ext")
	if rec.Code != http.StatusOK {
		t.Fatalf("同步刷新应 200：%d %s", rec.Code, rec.Body.String())
	}
}

// TestRefreshAsync_StatusRequiresVolume 缺 volume ⇒ 400（不静默返回「未运行」）。
func TestRefreshAsync_StatusRequiresVolume(t *testing.T) {
	t.Parallel()
	h := newAsyncRefreshHandlers(t, &blockingIndexRefresher{started: make(chan struct{}), release: make(chan struct{})})
	rec := httptest.NewRecorder()
	h.refreshVolumeStatusHandler(rec, httptest.NewRequest(http.MethodGet, "/api/volumes/refresh/status", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 volume 应 400：%d %s", rec.Code, rec.Body.String())
	}
}
