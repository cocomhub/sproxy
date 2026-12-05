// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volumes_refresh_async.go：卷索引重建的**异步执行 + 状态轮询**（2026-12-05）。
//
// 背景（生产实测）：大卷（1451 容器）`POST /api/volumes/refresh` 全量重扫 > 5 分钟，
// 客户端先超时（`Client.Timeout exceeded while awaiting headers`），而服务端仍在跑 ——
// 用户看到「失败」但实际在进行，且期间请求被阻塞。审计也不会落（handler 未返回）。
//
// 语义：
//   - `POST /api/volumes/refresh?volume=<v>&async=true` ⇒ **202** + 立即返回，后台执行；
//   - 同卷**单飞**：运行中重复 POST 只返回当前状态（不并发重扫）；
//   - `GET /api/volumes/refresh/status?volume=<v>` ⇒ 状态（running / started_at / ended_at /
//     message / status_code / error），客户端轮询到 `running=false` 即得最终结果；
//   - 审计仍由原 handler 写入（详情/结果一致），**中断后续跑**：重新 POST 即可（幂等重扫）。

import (
	"bytes"
	"context"
	"net/http"
	"time"
)

// refreshJobResult 是后台刷新任务的最终结果（HTTP 状态 + 文案）。
type refreshJobResult struct {
	Message string `json:"message"`
	Status  int    `json:"status_code"`
}

// volumeRefreshJob 复用通用 auditJob（单飞 + 结果缓存 + done 通道，零重复实现）。
type volumeRefreshJob = auditJob[refreshJobResult]

// volumeRefreshJobFor 取某卷的刷新任务（同卷单飞）。
func (h *Handlers) volumeRefreshJobFor(name string) *volumeRefreshJob {
	j, _ := h.jobFor("refresh|"+name, func() any { return &volumeRefreshJob{} }).(*volumeRefreshJob)
	return j
}

// refreshVolumeAsync 启动（或复用）后台刷新并立即回 202。
//
// 关键点：后台用 `context.WithoutCancel(r.Context())` —— 保留请求内的 actor/凭据等值，
// 但**客户端断开不中断**（否则大卷永远拿不到结果）；总时限沿用审计任务的 2h 上限。
func (h *Handlers) refreshVolumeAsync(w http.ResponseWriter, r *http.Request, volName string) {
	job := h.volumeRefreshJobFor(volName)
	job.start("卷刷新 "+volName, func(ctx context.Context) (refreshJobResult, error) {
		rec := &capturedResponseWriter{hdr: http.Header{}, code: http.StatusOK}
		// 复刻请求（body 已消费；query/headers 保留）⇒ 审计的 actor 与 detail 与原路径一致。
		// ctx 由 auditJob 提供（独立超时）；actor 等值来自原请求 ⇒ 审计口径不变。
		req := r.Clone(ctx)
		req.Body = http.NoBody
		h.refreshExternalVolume(rec, req, volName)
		res := refreshJobResult{Message: rec.text(), Status: rec.code}
		if rec.code >= http.StatusBadRequest {
			return res, &refreshStatusError{status: rec.code, msg: res.Message}
		}
		return res, nil
	}, nil) // nil ⇒ auditJob 不打日志（错误已在响应/状态里可见）
	snap := job.snapshot()
	msg := "已开始后台重建卷索引（可用 GET /api/volumes/refresh/status 轮询）"
	if !snap.running { // 已在跑或刚跑完 ⇒ 如实返回当前结果，不谎称「已开始」
		msg = snap.result.Message
		if snap.err != "" {
			msg = snap.err
		}
	}
	sendJSONResponse(w, refreshVolumeResponse{Success: true, Message: msg}, http.StatusAccepted)
}

// refreshStatusError 让 auditJob 记录失败原因（不含内部细节以外的东西：message 本就是用户面文案）。
type refreshStatusError struct {
	status int
	msg    string
}

func (e *refreshStatusError) Error() string { return e.msg }

// refreshVolumeStatusHandler 处理 GET /api/volumes/refresh/status?volume=<v>。
func (h *Handlers) refreshVolumeStatusHandler(w http.ResponseWriter, r *http.Request) {
	volName := r.URL.Query().Get("volume")
	if volName == "" {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缺少 volume 参数"}, http.StatusBadRequest)
		return
	}
	if h.volSet == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "卷功能未装配"}, http.StatusBadRequest)
		return
	}
	if !h.volumeAllowedFor(normalizeOwner(ownerFromRequest(r)), volName) {
		sendJSONResponse(w, map[string]any{"success": false, "message": msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}
	job := h.volumeRefreshJobFor(volName)
	snap := job.snapshot()
	resp := map[string]any{
		"success": true, "volume": volName, "running": snap.running,
		"message": snap.result.Message, "status_code": snap.result.Status, "error": snap.err,
	}
	if !snap.startedAt.IsZero() {
		resp["started_at"] = snap.startedAt.UTC().Format(time.RFC3339)
	}
	if !snap.endedAt.IsZero() {
		resp["ended_at"] = snap.endedAt.UTC().Format(time.RFC3339)
	}
	sendJSONResponse(w, resp, http.StatusOK)
}

// capturedResponseWriter 是最小 ResponseWriter（只收集状态码与 body），供后台任务复用
// 既有的「写 HTTP 响应」实现，避免把 handler 逻辑复制一遍。
type capturedResponseWriter struct {
	hdr  http.Header
	code int
	buf  bytes.Buffer
}

func (c *capturedResponseWriter) Header() http.Header { return c.hdr }

func (c *capturedResponseWriter) WriteHeader(code int) { c.code = code }

func (c *capturedResponseWriter) Write(b []byte) (int, error) { return c.buf.Write(b) }

func (c *capturedResponseWriter) text() string { return c.buf.String() }
