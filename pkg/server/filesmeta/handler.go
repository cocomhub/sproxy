// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

// handler.go 是文件自定义元数据（extra）的 **HTTP 面**（Phase 6：HTTP 面归域）。
//
// 迁移史：此前位于装配根 `pkg/server/files_meta_handler.go`。它只依赖「文件服务的 meta
// 读写」这一个能力，却让装配根长期持有本域两个 handler 与一个测试注入缝
// （`Handlers.metaSvcForTest`）。迁移后：
//   - 能力经 `Deps.Files`（窄接口 `MetaService`，`*files.Service` 天然满足）注入；
//   - 测试替身经构造注入（AGENTS 7b：不设包级 seam）；
//   - 路由在 `routes.go` 声明（判据 52），装配层只做注册。
//
// 对外行为逐字不变（判据 32）：同样的 body 上限、错误文案、状态码与审计动作。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// ActionFileMetaUpdate 是「元数据补录」的业务审计动作（R35-b 登记）。
// 迁移后常量随实现落到域包（R39：常量必须有非测试使用点）。
const ActionFileMetaUpdate = "file_meta_update"

// msgInvalidRequestBody 是 JSON 解析失败的统一文案。
const msgInvalidRequestBody = "请求体解析失败"

// MetaService 是本域需要的**文件元数据能力**（窄接口，3 个方法）。
// 生产实现是 `*files.Service`；测试可注入替身（构造注入，运行期不可变）。
type MetaService interface {
	UpdateMeta(ctx context.Context, in files.UpdateMetaInput) error
	RecordFileAudit(ctx context.Context, action, path, result, detail string)
	GetMetaInfo(ctx context.Context, in files.GetMetaInput) (files.MetaInfo, error)
}

// HandleUpdateMeta 处理 `PUT /api/files/meta?filename=<rel>`（补录 extra）。
//
// 模式语义：空 = merge（默认，新增非覆盖）；replace 整表替换；delete 删键。
func (p Service) HandleUpdateMeta(w http.ResponseWriter, r *http.Request) {
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": "filename 不能为空"})
		return
	}
	mode, extra, ok := p.readMetaUpdate(w, r)
	if !ok {
		return
	}
	svc := p.metaService()
	if svc == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]string{"error": "文件服务未装配"})
		return
	}
	err := svc.UpdateMeta(r.Context(), files.UpdateMetaInput{
		Owner:      authn.ActorFrom(r.Context()),
		RemotePath: filename,
		Extra:      extra,
		Mode:       mode,
	})
	if err != nil {
		switch {
		case errors.Is(err, files.ErrMetaUnavailable):
			httpjson.Send(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		default:
			// 底层校验失败（并发覆盖 / 无 sidecar / 不支持）→ 409（状态冲突，可重试）
			httpjson.Send(w, http.StatusConflict, map[string]string{"error": err.Error()})
		}
		return
	}
	// 业务审计（R35-b）：写面变更型路由留痕（动作 + 目标 + 成功）。
	svc.RecordFileAudit(r.Context(), ActionFileMetaUpdate, filename, "success", "meta extra update")
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "message": "meta extra 已更新"})
}

// readMetaUpdate 解析请求体并校验（body 上限 / mode 归一 / extra 限制）。
// 失败时直接写出 4xx/5xx 并返回 ok=false（把复杂度从 handler 主体移出，gocognit ≤15）。
func (p Service) readMetaUpdate(w http.ResponseWriter, r *http.Request) (files.MetaUpdateMode, map[string]any, bool) {
	maxExtra := int64(meta.DefaultMaxExtraBytes)
	if cfg := p.cfg(); cfg != nil {
		if v := int64(cfg.MaxFileMetaBytes); v > 0 {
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
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（元数据写入口）
	if err := dec.Decode(&req); err != nil {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": msgInvalidRequestBody})
		return "", nil, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": msgInvalidRequestBody})
		return "", nil, false
	}
	// 读至 EOF 触发 SproxySig bodyValidator 哈希比对（Decode 不保证读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": msgInvalidRequestBody})
		return "", nil, false
	}
	// 模式归一：空 = merge（默认，用户裁定：新增非覆盖）；replace 整表替换；delete 删键。
	mode := files.MetaUpdateMerge
	switch req.Mode {
	case "", files.MetaUpdateMerge:
	case files.MetaUpdateReplace, files.MetaUpdateDelete:
		mode = req.Mode
	default:
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": "mode 非法（merge|replace|delete）"})
		return "", nil, false
	}
	extra := normalizeMetaUpdateExtra(req.Extra, mode)
	if msg, ok := validateMetaExtra(extra, mode, maxExtra); !ok {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": msg})
		return "", nil, false
	}
	return mode, extra, true
}

// normalizeMetaUpdateExtra 归一请求 extra：
//   - merge/replace 走 meta.TrimExtra（字符串去空白，空串键丢弃）；
//   - delete 的**值被忽略**（客户端常以空串/占位值提交待删键）⇒ 只保留键集合，
//     不能让 TrimExtra 把空串值的键丢掉（否则 400 且删不掉）。
func normalizeMetaUpdateExtra(extra map[string]any, mode files.MetaUpdateMode) map[string]any {
	if mode != files.MetaUpdateDelete {
		return meta.TrimExtra(extra)
	}
	out := make(map[string]any, len(extra))
	maps.Copy(out, extra)
	return out
}

// validateMetaExtra 校验 extra 与模式的一致性；返回 (错误文案, 是否通过)。
func validateMetaExtra(extra map[string]any, mode files.MetaUpdateMode, maxExtra int64) (string, bool) {
	if mode == files.MetaUpdateDelete {
		if len(extra) == 0 {
			return "--delete 至少指定一个键", false
		}
		return "", true
	}
	if err := meta.ValidateExtraLimit(extra, maxExtra); err != nil {
		return err.Error(), false
	}
	if len(extra) == 0 {
		return "extra 不能为空", false
	}
	return "", true
}

// HandleGetMeta 处理 `GET /api/files/meta?filename=<rel>`。
// 响应：`{"extra": {...}}`（文件存在但无 extra → 空对象；文件不存在 → 404）。
func (p Service) HandleGetMeta(w http.ResponseWriter, r *http.Request) {
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": "filename 不能为空"})
		return
	}
	svc := p.metaService()
	if svc == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]string{"error": "文件服务未装配"})
		return
	}
	info, err := svc.GetMetaInfo(r.Context(), files.GetMetaInput{
		Owner:      authn.ActorFrom(r.Context()),
		RemotePath: filename,
	})
	if err != nil {
		if he, ok := err.(*files.HTTPError); ok {
			httpjson.Send(w, he.Status, map[string]string{"error": he.Message})
			return
		}
		httpjson.Send(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if info.Extra == nil {
		info.Extra = map[string]any{}
	}

	// mtime/ctime（原始文件时间，RFC3339Nano UTC；空则省略——additive 字段，旧客户端不受影响）。
	//
	// `extra` 里**剔除 `tags` 键**（2026-12-10 格式统一）：标签的存储形态是 `extra.tags`，
	// 但对外投影是顶层 `tags`（单一可见形态）。两者同时出现会让客户端看到**同一事实两份**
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
	httpjson.Send(w, http.StatusOK, resp)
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
