// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// create_async.go：用户卷**后台创建**（`POST /api/volumes/user?async=true` +
// `GET /api/volumes/user/status?name=<n>`）。
//
// 背景（真机）：secretdata over 远程卷首次注册（或重启恢复无快照时）`NewFS→loadIndex`
// 会全量扫描容器树 + 解密 meta，耗时可达数分钟。同步 HTTP 请求会被客户端/网关超时误判为
// 失败，用户重试还会并发第二轮扫描；而把「半成品卷」提前注册进数据面又违反 fail-closed
// （读面会看到空/不完整视图，GC/巡检可能误判孤儿）。
//
// 设计（方案 A）：注册请求立即回 202 并启动后台作业，**扫描成功后**才落 store + 进入卷集；
// 失败则不创建卷并在状态端点回显错误（可重试）。同 `(owner, name)` 单飞；进行中同步创建/
// 删除请求被 409 拒绝，避免并发重复构造或删除后卷突然出现。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/asyncjob"
	serverenclosure "github.com/cocomhub/sproxy/pkg/server/enclosure"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/secrets"
)

// createJobResult 是后台建卷任务的最终用户面结果（HTTP 状态 + 文案）。
type createJobResult struct {
	Message string `json:"message"`
	Status  int    `json:"status_code"`
}

// createJob 是用户卷后台创建作业（同一 (owner, name) 单飞）。
type createJob = asyncjob.Job[createJobResult]

// createAsyncResponse 是异步建卷/状态端点的响应体。
type createAsyncResponse struct {
	Success    bool   `json:"success"`
	Name       string `json:"name"`
	Running    bool   `json:"running"`
	Message    string `json:"message,omitempty"`
	StatusCode int    `json:"status_code,omitempty"`
	Error      string `json:"error,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	EndedAt    string `json:"ended_at,omitempty"`
}

// createStatusError 让后台任务失败时携带 HTTP 状态码（asyncjob 只保留 error 文本 + 原值）。
type createStatusError struct {
	status int
	msg    string
}

func (e *createStatusError) Error() string { return e.msg }

// captureResponseWriter 是最小 ResponseWriter（只收集状态码与 body），供后台创建任务复用
// 既有的同步写面实现（CreatePlainUserVolume/CreateNestedUserVolume），不复制业务逻辑。
type captureResponseWriter struct {
	hdr  http.Header
	code int
	buf  bytes.Buffer
}

func newCaptureResponseWriter() *captureResponseWriter {
	return &captureResponseWriter{hdr: http.Header{}, code: http.StatusOK}
}

func (c *captureResponseWriter) Header() http.Header         { return c.hdr }
func (c *captureResponseWriter) WriteHeader(code int)        { c.code = code }
func (c *captureResponseWriter) Write(b []byte) (int, error) { return c.buf.Write(b) }

// createJobKey 返回创建任务键（NUL 分隔，避免 owner/name 组合歧义）。
func createJobKey(owner, name string) string {
	return "create\x00" + owner + "\x00" + name
}

// createJobFor 取/建该 (owner, name) 的创建作业（同 key 单飞）。
func (s *Service) createJobFor(owner, name string) *createJob {
	j, _ := s.createJobs.GetOrCreate(createJobKey(owner, name), func() any { return &createJob{} }).(*createJob)
	return j
}

// createJobRunning 报告该 (owner, name) 是否有进行中的后台创建任务。
func (s *Service) createJobRunning(owner, name string) bool {
	if s == nil {
		return false
	}
	raw, ok := s.createJobs.Get(createJobKey(owner, name))
	if !ok {
		return false
	}
	j, ok := raw.(*createJob)
	return ok && j.Snapshot().Running
}

// createAsyncRequested 报告本次建卷请求是否显式要求后台执行（与 refresh 的 async=true 同形）。
func createAsyncRequested(r *http.Request) bool {
	return r != nil && r.URL != nil && r.URL.Query().Get("async") == "true"
}

// captureErrorMessage 从捕获的同步 handler 响应体提取用户可读错误（error/message 字段）。
func captureErrorMessage(rec *captureResponseWriter) string {
	if rec == nil {
		return ""
	}
	if txt := rec.buf.Bytes(); len(txt) > 0 {
		var body map[string]any
		if json.Unmarshal(txt, &body) == nil {
			for _, k := range []string{"error", "message"} {
				if s, ok := body[k].(string); ok && strings.TrimSpace(s) != "" {
					return s
				}
			}
		}
		if raw := strings.TrimSpace(rec.buf.String()); raw != "" {
			return raw
		}
	}
	if txt := http.StatusText(rec.code); txt != "" {
		return txt
	}
	return "用户卷创建失败"
}

// statusFromCreateError 从任务原值中取 HTTP 状态码（非 createStatusError ⇒ 500）。
func statusFromCreateError(err error) int {
	var se *createStatusError
	if errors.As(err, &se) && se.status > 0 {
		return se.status
	}
	return http.StatusInternalServerError
}

// formatJobTime 把时间格式化为 RFC3339（零值 ⇒ 空串，不输出 0001-01-01）。
func formatJobTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// HandleCreateStatus 处理 GET /api/volumes/user/status?name=<n>：返回异步创建任务状态。
//
// 语义：
//   - owner 从认证派生，跨 owner 查询只会得到「无任务」，不泄他人任务存在性；
//   - 无任务时若 store 已有该卷 ⇒ 说明已完成（或由同步接口创建），message 明确提示；
//   - 有任务：running 期不回显上一次失败/成功结果；完成后回显 message/status_code/error。
func (s *Service) HandleCreateStatus(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, map[string]string{"error": msgUserVolumeUnavailable}, http.StatusServiceUnavailable)
		return
	}
	if s.userVolumes == nil {
		sendJSON(w, map[string]string{"error": "用户卷功能未装配"}, http.StatusBadRequest)
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		sendJSON(w, map[string]string{"error": "name 必填"}, http.StatusBadRequest)
		return
	}
	if !storage.ValidSegmentName(name) {
		sendJSON(w, map[string]string{"error": "卷名非法"}, http.StatusBadRequest)
		return
	}
	sendJSON(w, s.createStatusFor(owner, name), http.StatusOK)
}

// createStatusFor 汇总某 (owner, name) 的当前创建状态（POST 202 与 GET status 共用）。
func (s *Service) createStatusFor(owner, name string) createAsyncResponse {
	resp := createAsyncResponse{Success: true, Name: name}
	raw, ok := s.createJobs.Get(createJobKey(owner, name))
	if !ok {
		if v, _ := s.userVolumes.Get(owner, name); v != nil {
			resp.Message = "用户卷已存在（创建任务已完成或由同步请求创建）: " + name
			return resp
		}
		resp.Message = "未找到该卷的创建任务: " + name
		return resp
	}
	j, ok := raw.(*createJob)
	if !ok {
		resp.Message = "未找到该卷的创建任务: " + name
		return resp
	}
	snap := j.Snapshot()
	resp.Running = snap.Running
	resp.StartedAt = formatJobTime(snap.StartedAt)
	resp.EndedAt = formatJobTime(snap.EndedAt)
	switch {
	case snap.Running:
		resp.Message = "正在后台创建用户卷（扫描中）: " + name
	case snap.Err != "":
		resp.Message = snap.Err
		resp.Error = snap.Err
		resp.StatusCode = statusFromCreateError(snap.ErrValue)
	case snap.Result.Message != "" || snap.Result.Status != 0:
		resp.Message = snap.Result.Message
		resp.StatusCode = snap.Result.Status
	default:
		resp.Message = "未找到该卷的创建任务: " + name
	}
	return resp
}

// startCreateAsync 启动（或复用进行中的）后台建卷任务并立即回 202。
//
// 请求 ctx 只用于取 actor/owner 等值（context.WithoutCancel）：客户端断开/HTTP 超时不得
// 中断已开始的创建与扫描；任务自身上限沿用 asyncjob.Timeout（2h）。
func (s *Service) startCreateAsync(w http.ResponseWriter, r *http.Request, owner string, req createUserVolumeRequest,
	v volume.Volume, acl volume.ACL) {
	job := s.createJobFor(owner, req.Name)
	wasRunning := job.Snapshot().Running
	reqCtx := context.WithoutCancel(r.Context())
	reqCopy := r.Clone(reqCtx)
	job.Start("创建用户卷 "+req.Name, func(_ context.Context) (createJobResult, error) {
		runCtx, cancel := context.WithTimeout(reqCtx, asyncjob.Timeout)
		defer cancel()
		rec := newCaptureResponseWriter()
		reqForJob := reqCopy.Clone(runCtx)
		volCtx := s.wrapScanJournal(secrets.WithOwner(runCtx, owner), owner, v.Type, req.Name)
		if tv, nested := serverenclosure.TranslateNestedVolume(v); nested {
			s.CreateNestedUserVolume(rec, reqForJob, volCtx, owner, req, v, acl, tv)
		} else {
			s.CreatePlainUserVolume(rec, reqForJob, volCtx, owner, req, v, acl)
		}
		if rec.code >= http.StatusBadRequest {
			msg := captureErrorMessage(rec)
			return createJobResult{Message: msg, Status: rec.code}, &createStatusError{status: rec.code, msg: msg}
		}
		return createJobResult{Message: "用户卷创建成功: " + req.Name, Status: rec.code}, nil
	}, s.logger)
	resp := s.createStatusFor(owner, req.Name)
	if resp.Running {
		if wasRunning {
			resp.Message = "该卷正在后台创建中（扫描中）: " + req.Name
		} else {
			resp.Message = "已开始后台创建用户卷（扫描中，可用 GET /api/volumes/user/status?name=" + req.Name + " 轮询）"
		}
	}
	sendJSON(w, resp, http.StatusAccepted)
}
