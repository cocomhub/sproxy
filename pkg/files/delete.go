// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// delete.go 是删除族的 **HTTP 面**：`POST /delete`（薄适配）与 `POST /api/batch/delete`
// 的 DTO 与逐条处理，自 `pkg/server/delete_handler.go` 整族迁入（接收者由 *Handlers 改为
// *Service）。
//
// 分工（D-2 第 4 片）：**领域逻辑在 write_ops.go 的 `DeleteFile`**（文件级互斥、跨卷定位、
// checksum 门禁、配额/卷池/台账释放、计量与审计），本文件只保留「解析请求 → 调域方法 →
// 写响应」与批量族的逐条结果聚合。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpx"
)

// errMsgEmptyFilename 是 filename 查询参数缺失时的响应文案（随本族自 pkg/server/errors.go
// 迁入）：与 pkg/server.errors.go 同值——该常量在装配层另有 2 个消费者（下载路径解析），
// 故两侧各留一份（等价副本，只影响文案字面量，与其余 errMsg* 副本同一约定）。
const errMsgEmptyFilename = "文件名不能为空"

// BatchDeleteRequest 批量删除请求体。
type BatchDeleteRequest struct {
	Files []BatchDeleteFile `json:"files"`
	// Soft 为 true 时逐条**软删**（移入回收站，可恢复）——与单条 `POST /delete?soft=true` 对齐。
	// 为什么需要（缺陷修复 2026-11-26）：Web UI 的「删除所选」走批量族，而批量族**没有软删入口**
	// ⇒ 同一界面「单条删除可恢复、批量删除不可恢复」，违反「删除必须可恢复」的既定语义。
	// 缺省 false 保持零回归（CLI/旧客户端行为不变）。
	Soft *bool `json:"soft,omitempty"`
}

// BatchDeleteFile 批量删除中的单条文件。
type BatchDeleteFile struct {
	Filename string `json:"filename"`
	Checksum string `json:"checksum"`
	// Volume 是显式卷名（可选；多卷部署/跨卷同名时必须指定，避免落到默认卷或歧义）。
	Volume string `json:"volume,omitempty"`
}

// Delete 处理 POST /delete?filename=<name>[&volume=<v>]。
// 要求 X-File-Checksum 头与文件实际 checksum 匹配才删除（防误删）。
//
// 本处理器只做「解析入参 → 调域方法 → 写响应」；全部领域逻辑（文件级互斥、跨卷定位、
// checksum 门禁、配额/卷池/台账释放、审计）在 write_ops.go 的 DeleteFile 内。
func (s *Service) Delete(w http.ResponseWriter, r *http.Request) {
	// soft 语义：显式 `?soft=true` 才软删（历史契约不变——API/CLI 默认仍是硬删）；
	// **页面级**「默认删除方式」由 Web UI 读 /api/ui/prefs 后显式传入，避免改协议默认值。
	soft := r.URL.Query().Get("soft") == "true"
	res, err := s.DeleteFile(r.Context(), DeleteFileInput{
		Owner:            s.rt.actorOf(r),
		RemotePath:       r.URL.Query().Get("filename"),
		ExpectedChecksum: r.Header.Get(headerFileChecksum),
		ExplicitVol:      r.URL.Query().Get("volume"),
		SoftDelete:       soft,
	})
	if err != nil {
		if he, ok := errors.AsType[*HTTPError](err); ok {
			s.sendJSON(w, UploadResponse{Success: false, Message: he.Message}, he.Status)
			return
		}
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgDeleteFile}, http.StatusInternalServerError)
		return
	}
	// outcome：deleted / absent（幂等删除也说真话，客户端无需解析中文）。
	s.sendJSON(w, UploadResponse{Success: true, Message: res.Message, Outcome: res.Outcome}, http.StatusOK)
}

// processBatchDeleteItem 处理单条批量删除：**在域方法之上**循环（P2-c）。
//
// 语义与错误聚合逐字不变：路径校验、跨卷定位、checksum 门禁、配额/卷池/checksum 台账释放
// 由 DeleteFile 承担；批量族的两项**历史差异**以入参显式表达——`AllowMissing`（缺文件按幂等
// 成功）与 `SkipFileLock`（不因并发上传把整批变成 409），本函数只做文案映射与结果聚合。
func (s *Service) processBatchDeleteItem(ctx context.Context, owner string, f BatchDeleteFile, soft bool) BatchOperationResult {
	result := BatchOperationResult{Filename: f.Filename}
	if !s.batchDeleteVolumeValid(owner, f.Volume) {
		result.Message = "卷不存在或无权访问"
		return result
	}
	res, err := s.DeleteFile(ctx, DeleteFileInput{
		Owner:            owner,
		RemotePath:       f.Filename,
		ExpectedChecksum: f.Checksum,
		ExplicitVol:      f.Volume,
		AllowMissing:     true,
		SkipFileLock:     true,
		SoftDelete:       soft,
	})
	if err != nil {
		result.Message = batchDeleteMessage(err)
		return result
	}
	result.Success = true
	result.Outcome = res.Outcome
	if res.Idempotent {
		result.Message = res.Message // 「文件不存在（幂等删除）」
		return result
	}
	result.Message = "删除成功"
	return result
}

// batchDeleteVolumeValid 校验显式卷存在且在 owner 视图内（单卷/未装配卷集时跳过）。
// 为什么：AllowMissing 会把显式错卷的「定位未命中」读成「文件不存在（幂等删除）」并回
// success/absent —— 批量接口声称删成功而文件其实仍在别处；显式错卷必须逐条失败（与单条
// 404 同口径），而**真实存在卷上的缺失文件**仍保持幂等 absent 语义。
func (s *Service) batchDeleteVolumeValid(owner, vol string) bool {
	if vol == "" || s.rt.volSet() == nil {
		return true
	}
	v, ok := s.volByName(owner, vol)
	return ok && v.Authorize(owner)
}

// batchDeleteMessage 把删除域错误映射为**批量族的历史文案**（仅三项与单条族不同；其余一致）。
// 按 `HTTPError.Reason`（稳定标识）分派，不比对中文。
func batchDeleteMessage(err error) string {
	var he *HTTPError
	if !errors.As(err, &he) {
		return "删除失败"
	}
	switch he.Reason {
	case reasonPathInvalid:
		return "无效的文件路径" // 单条族回 errMsgInvalidFilename
	case reasonChecksumMissing:
		return "缺少 checksum" // 单条族回 errMsgMissingChecksum
	case reasonRemoveFailed:
		return "删除失败" // 单条族回 errMsgDeleteFile
	default:
		return he.Message
	}
}

// BatchDelete 处理 POST /api/batch/delete。
// 请求体 JSON：{"files": [{"file_name": "...", "checksum": "..."}]}
// 继续处理模式：单条失败不影响其余文件。
func (s *Service) BatchDelete(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	var req BatchDeleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: "无法解析请求体"}, http.StatusBadRequest)
		return
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: "请求体校验失败"}, http.StatusBadRequest)
		return
	}
	if len(req.Files) == 0 {
		s.sendJSON(w, UploadResponse{Success: false, Message: "files 不能为空"}, http.StatusBadRequest)
		return
	}
	owner := s.rt.actorOf(r)
	// soft：仅当显式传 true 才软删（历史契约不变；页面按用户配置显式传）。
	soft := req.Soft != nil && *req.Soft
	results := make([]BatchOperationResult, 0, len(req.Files))
	for _, f := range req.Files {
		results = append(results, s.processBatchDeleteItem(r.Context(), owner, f, soft))
	}
	s.sendJSON(w, BatchResponse{Results: results}, http.StatusOK)
}
