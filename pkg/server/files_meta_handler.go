// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// files_meta_handler.go 实现 `PUT /api/files/meta`（方案②：已上传文件的元数据补录）。
//
// 请求：PUT /api/files/meta?filename=<rel>
//      body: {"extra": {"code":"MOVIE-001","maker":"STUDIO X", ...}}
// 响应：{"success":true,"message":"..."}
//
// 语义：经 pkg/files.Service.UpdateMeta → 卷 FS 的 UpdateMetaExtra（旁路读-校验-合并-写
// sidecar，不重算内容哈希）。仅对**已有 sidecar** 的文件生效（无基线拒绝，fail-closed）。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// ActionFileMetaUpdate 是「元数据补录」的业务审计动作（R35-b 登记）。
const ActionFileMetaUpdate = "file_meta_update"

// metaUpdateService 是元数据补录依赖的最小能力面（便于测试注入替身）。
type metaUpdateService interface {
	UpdateMeta(ctx context.Context, input files.UpdateMetaInput) error
	GetMeta(ctx context.Context, input files.GetMetaInput) (map[string]any, error)
	RecordFileAudit(ctx context.Context, action, object, result, detail string)
}

// metaInfoReader 返回带时间信息的 meta 读取服务（与 metaUpdater 同一实现）。
func (h *Handlers) metaInfoReader() metaInfoService {
	if h.metaSvcForTest != nil {
		if mi, ok := h.metaSvcForTest.(metaInfoService); ok {
			return mi
		}
	}
	return h.fileService()
}

// metaInfoService 是 meta 读取（含 mtime/ctime）的最小能力面。
type metaInfoService interface {
	metaUpdateService
	GetMetaInfo(ctx context.Context, input files.GetMetaInput) (files.MetaInfo, error)
}

// metaUpdater 返回元数据补录服务（测试可经 metaSvcForTest 注入替身）。
func (h *Handlers) metaUpdater() metaUpdateService {
	if h.metaSvcForTest != nil {
		return h.metaSvcForTest
	}
	return h.fileService()
}

func (h *Handlers) updateFileMeta(w http.ResponseWriter, r *http.Request) {
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		sendJSONResponse(w, map[string]string{"error": "filename 不能为空"}, http.StatusBadRequest)
		return
	}
	maxExtra := int64(meta.DefaultMaxExtraBytes)
	if h.cfgPtr != nil {
		if v := int64(h.cfgPtr.Load().MaxFileMetaBytes); v > 0 {
			maxExtra = v
		}
	}
	// 额外 1 MiB 容纳 {"extra":...,"mode":...} 外壳与 JSON 转义；Extra 本身由
	// ValidateExtraLimit 精确限制。
	r.Body = http.MaxBytesReader(w, r.Body, maxExtra+(1<<20))
	var req struct {
		Extra map[string]any       `json:"extra"`
		Mode  files.MetaUpdateMode `json:"mode,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		sendJSONResponse(w, map[string]string{"error": msgInvalidRequestBody}, http.StatusBadRequest)
		return
	}
	// 模式归一：空 = merge（默认，用户裁定：新增非覆盖）；replace 整表替换；delete 删键。
	mode := files.MetaUpdateMerge
	switch req.Mode {
	case "", files.MetaUpdateMerge:
	case files.MetaUpdateReplace, files.MetaUpdateDelete:
		mode = req.Mode
	default:
		sendJSONResponse(w, map[string]string{"error": "mode 非法（merge|replace|delete）"}, http.StatusBadRequest)
		return
	}
	extra := meta.TrimExtra(req.Extra)
	if mode != files.MetaUpdateDelete {
		if err := meta.ValidateExtraLimit(extra, maxExtra); err != nil {
			sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		if len(extra) == 0 {
			sendJSONResponse(w, map[string]string{"error": "extra 不能为空"}, http.StatusBadRequest)
			return
		}
	} else if len(extra) == 0 {
		sendJSONResponse(w, map[string]string{"error": "--delete 至少指定一个键"}, http.StatusBadRequest)
		return
	}
	err := h.metaUpdater().UpdateMeta(r.Context(), files.UpdateMetaInput{
		Owner:      ownerFromRequest(r),
		RemotePath: filename,
		Extra:      extra,
		Mode:       mode,
	})
	if err != nil {
		switch {
		case errors.Is(err, files.ErrMetaUnavailable):
			sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusServiceUnavailable)
		default:
			// 底层校验失败（并发覆盖 / 无 sidecar / 不支持）→ 409（状态冲突，可重试）
			sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusConflict)
		}
		return
	}
	// 业务审计（R35-b）：写面变更型路由留痕（动作 + 目标 + 成功）。
	h.metaUpdater().RecordFileAudit(r.Context(), ActionFileMetaUpdate, filename, "success", "meta extra update")
	sendJSONResponse(w, map[string]any{"success": true, "message": "meta extra 已更新"}, http.StatusOK)
}

// getFileMeta 读取文件的自定义元数据 extra（GET /api/files/meta?filename=<rel>）。
// 响应：{"extra": {...}}（文件存在但无 extra → 空对象；文件不存在 → 404）。
func (h *Handlers) getFileMeta(w http.ResponseWriter, r *http.Request) {
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		sendJSONResponse(w, map[string]string{"error": "filename 不能为空"}, http.StatusBadRequest)
		return
	}
	info, err := h.metaInfoReader().GetMetaInfo(r.Context(), files.GetMetaInput{
		Owner:      ownerFromRequest(r),
		RemotePath: filename,
	})
	if err != nil {
		if he, ok := err.(*files.HTTPError); ok {
			sendJSONResponse(w, map[string]string{"error": he.Message}, he.Status)
			return
		}
		sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		return
	}
	if info.Extra == nil {
		info.Extra = map[string]any{}
	}
	// mtime/ctime（原始文件时间，RFC3339Nano UTC；空则省略——additive 字段，旧客户端不受影响）。
	//
	// `extra` 里**剔除 `tags` 键**（2026-12-10 格式统一）：标签的存储形态是 `extra.tags`，
	// 但对外投影是顶层 `tags`（单一可见形态）。两者同时出现在响应里会让客户端看到**同一事实两份**
	// （且可能不一致：顶层来自 EffectiveTags 合并历史字段）。存储仍是 extra.tags，不产生第二份数据。
	resp := map[string]any{"extra": extraWithoutTags(info.Extra)}
	if info.MTime != "" {
		resp["mtime"] = info.MTime
	}
	if info.CTime != "" {
		resp["ctime"] = info.CTime
	}
	// tags/内容摘要（additive）：本地侧车（download --with-meta）靠它们判断归属与展示标签。
	if len(info.Tags) > 0 {
		resp["tags"] = info.Tags
	}
	if info.TotalSHA256 != "" {
		resp["total_sha256"] = info.TotalSHA256
	}
	if info.Size > 0 {
		resp["size"] = info.Size
	}
	sendJSONResponse(w, resp, http.StatusOK)
}

// extraWithoutTags 返回去掉 `tags` 键的 extra 副本（对外投影去重；不修改入参）。
func extraWithoutTags(extra map[string]any) map[string]any {
	if len(extra) == 0 {
		return extra
	}
	if _, ok := extra[meta.TagsExtraKey]; !ok {
		return extra
	}
	out := make(map[string]any, len(extra))
	for k, v := range extra {
		if k == meta.TagsExtraKey {
			continue
		}
		out[k] = v
	}
	return out
}
