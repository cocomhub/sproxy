// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// ai_insight_handler.go 是 /api/ai/summarize + /api/ai/tag 端点实现：
//
//   - POST /api/ai/summarize?filename=<rel> → 200 {summary} | 400 未启用/非文本 | 404 | 502 网关失败
//   - POST /api/ai/tag?filename=<rel> → 200 {tags:[...]} | 同上
//   - owner 隔离（只能洞察自己文件）+ ValidateFilePath 防穿越。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/textx"
	"github.com/cocomhub/sproxy/pkg/llmgate"
	"github.com/cocomhub/sproxy/pkg/pathguard"
)

// sampleLimit 是抽样字节上限（首 4KiB，成本有界）。
const sampleLimit = 4 << 10

// writeAISampleError 把「抽样读文件」的失败映射成状态码。
//
// 为什么需要（2026-12-04 审计）：此前两个 handler 都写成
//
//	if err == ErrNotTextFile { 400 } else { 404 "文件不存在" }
//
// 两个问题：① 哨兵用 `==` 比较，任何包装（`%w`）都会让它静默失效；
// ② **其余所有错误（权限/IO/后端不可达）全被说成「文件不存在」** —— 用户会去刷新列表找文件，
// 而真实原因是读不了。现在：`errors.Is` 判哨兵；`fs.ErrNotExist` → 404；其余 → 500 带原因。
func writeAISampleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotTextFile):
		writeAIError(w, http.StatusBadRequest, "非文本文件")
	case errors.Is(err, fs.ErrNotExist):
		writeAIError(w, http.StatusNotFound, "文件不存在")
	default:
		writeAIError(w, http.StatusInternalServerError, "读取文件失败: "+err.Error())
	}
}

// aiSample 读取文件首 4KiB（**卷感知**：本地卷走 OpenDecrypted，外部卷/加密卷走卷 FS
// 的透明解密读）。缺陷修复（2026-10-21）：此前只用 `tenantFor(owner)` 的默认租户根 ⇒
// 位于外部卷（含 secretdata 加密卷）的文件一律「文件不存在」。
// 返回抽样文本 + mtime；空文本 → ErrNotTextFile。
func (h *Handlers) aiSample(ctx context.Context, owner, rel, volumeHint string) (string, int64, error) {
	src, ok := h.resolveOwnerSource(ctx, owner, rel, volumeHint)
	if !ok || src == nil {
		return "", 0, os.ErrNotExist
	}
	rc, err := src.OpenRead(ctx)
	if err != nil {
		return "", 0, err
	}
	defer rc.Close()
	// 缓存键用 mtime：外部卷无本地 mtime ⇒ 用 Stat 的 MTime（FS 提供，可能为 0 = 不缓存命中退化）。
	mtime := int64(0)
	if src.Local != nil {
		if fi, serr := src.Local.Stat(src.Rel); serr == nil {
			mtime = fi.ModTime().UnixNano()
		}
	}
	data, err := io.ReadAll(io.LimitReader(rc, sampleLimit))
	if err != nil {
		return "", 0, err
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", 0, ErrNotTextFile
	}
	return text, mtime, nil
}

// handleSummarize 处理 /api/ai/summarize（owner 隔离：handler 由认证层注入 owner）。
func (h *Handlers) handleAISummarize(w http.ResponseWriter, r *http.Request, owner string, ai *AIInsight) {
	if !ai.Enabled() {
		writeAIError(w, http.StatusBadRequest, "AI 洞察未启用")
		return
	}
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		writeAIError(w, http.StatusBadRequest, "filename 必填")
		return
	}
	if _, err := pathguard.ValidateFilePath(filename); err != nil {
		writeAIError(w, http.StatusBadRequest, err.Error())
		return
	}
	volName := r.URL.Query().Get("volume")
	cacheKey := filename
	if volName != "" {
		cacheKey = volName + ":" + filename
	}
	text, mtime, err := h.aiSample(r.Context(), owner, filename, volName)
	if err != nil {
		writeAISampleError(w, err)
		return
	}
	// 缓存命中（mtime 未变）
	if got, _, ok, _ := ai.Cache().Get(r.Context(), owner, cacheKey, "sum", mtime); ok {
		httpjson.WriteBody(w, http.StatusOK, got)
		return
	}
	// 配额前置门（roadmap 11.9-⑦）：超限 429 不调网关 + quota_exceeded 审计。
	if ai.Quota() != nil {
		est := len(text) / 4
		if qerr := ai.Quota().CheckAndCharge(owner, est); qerr != nil {
			h.RecordAudit(r.Context(), AuditEvent{
				Action: ActionAISummarize, ObjectType: "file", Object: filename,
				Result: "quota_exceeded", Detail: qerr.Error(),
			})
			writeAIError(w, http.StatusTooManyRequests, "AI 配额超限: "+qerr.Error())
			return
		}
	}
	system, user := insightPrompts(filename, text)
	resp, err := ai.Advise(r.Context(), system, user)
	if err != nil {
		h.RecordAudit(r.Context(), AuditEvent{
			Action: ActionAISummarize, ObjectType: "file", Object: filename,
			Result: AuditResultError, Detail: err.Error(),
		})
		writeAIError(w, http.StatusBadGateway, "AI 网关失败: "+err.Error())
		return
	}
	summary := textx.TruncateRunes(resp, maxSummaryRunes, "")
	h.RecordAudit(r.Context(), AuditEvent{
		Action: ActionAISummarize, ObjectType: "file", Object: filename,
		Result: AuditResultSuccess, Detail: fmt.Sprintf("tokens≈%d", len(text)/4),
	})
	body, _ := json.Marshal(map[string]string{"summary": summary})
	_ = ai.Cache().Put(r.Context(), owner, cacheKey, "sum", mtime, body)
	httpjson.WriteBody(w, http.StatusOK, body)
}

// handleAITag 处理 /api/ai/tag。
func (h *Handlers) handleAITag(w http.ResponseWriter, r *http.Request, owner string, ai *AIInsight) {
	if !ai.Enabled() {
		writeAIError(w, http.StatusBadRequest, "AI 洞察未启用")
		return
	}
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		writeAIError(w, http.StatusBadRequest, "filename 必填")
		return
	}
	if _, err := pathguard.ValidateFilePath(filename); err != nil {
		writeAIError(w, http.StatusBadRequest, err.Error())
		return
	}
	volName := r.URL.Query().Get("volume")
	cacheKey := filename
	if volName != "" {
		cacheKey = volName + ":" + filename
	}
	text, mtime, err := h.aiSample(r.Context(), owner, filename, volName)
	if err != nil {
		writeAISampleError(w, err)
		return
	}
	if got, _, ok, _ := ai.Cache().Get(r.Context(), owner, cacheKey, "tag", mtime); ok {
		httpjson.WriteBody(w, http.StatusOK, got)
		return
	}
	if ai.Quota() != nil {
		est := len(text) / 4
		if qerr := ai.Quota().CheckAndCharge(owner, est); qerr != nil {
			h.RecordAudit(r.Context(), AuditEvent{
				Action: ActionAITag, ObjectType: "file", Object: filename,
				Result: "quota_exceeded", Detail: qerr.Error(),
			})
			writeAIError(w, http.StatusTooManyRequests, "AI 配额超限: "+qerr.Error())
			return
		}
	}
	system, user := insightPrompts(filename, text)
	resp, err := ai.Advise(r.Context(), system, user)
	if err != nil {
		h.RecordAudit(r.Context(), AuditEvent{
			Action: ActionAITag, ObjectType: "file", Object: filename,
			Result: AuditResultError, Detail: err.Error(),
		})
		writeAIError(w, http.StatusBadGateway, "AI 网关失败: "+err.Error())
		return
	}
	tags := normalizeTags(resp)
	h.RecordAudit(r.Context(), AuditEvent{
		Action: ActionAITag, ObjectType: "file", Object: filename,
		Result: AuditResultSuccess, Detail: fmt.Sprintf("tags=%d", len(tags)),
	})
	body, _ := json.Marshal(map[string]any{"tags": tags})
	_ = ai.Cache().Put(r.Context(), owner, cacheKey, "tag", mtime, body)
	httpjson.WriteBody(w, http.StatusOK, body)
}

// writeAIError 写 JSON 错误。
func writeAIError(w http.ResponseWriter, code int, msg string) {
	httpjson.SendError(w, code, msg)
}

var _ = llmgate.Client{}
var _ = slog.Default
