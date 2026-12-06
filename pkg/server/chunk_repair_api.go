// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// chunk_repair_api.go：「只修复缺失分块」HTTP 面（2026-12-04）。
//
// 背景：某卷若干文件各缺 1 个数据分块，全量重传 1.6 GB 才能补 144 MB。meta 里每块都有
// `OrigSHA256/EncSHA256/EncMD5`，收敛档下可**重算同名同字节密文** ⇒ 只上传缺失块即可
// （实现见 `pkg/volume/secretdata.RepairChunksFromLocalSource`）。
//
// 安全前提（用户要求「原始文件不能丢失」）：修复前**先备份** meta blob + 分块计划 + 容器清单，
// 备份失败即中止；源文件**只读**；默认 dry-run，需显式 `dry_run=false` 才写。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// auditActionChunkRepair 是「只修缺失分块」的业务审计动作名（R35-b）。
const auditActionChunkRepair = "chunk_repair"

// chunkRepairRequest 是 POST /api/volumes/{name}/repair-chunks 的请求体。
type chunkRepairRequest struct {
	// Path 是**卷内 rel**（可带或不带 `<owner>/user/` 前缀；服务端按调用者 owner 归一）。
	Path string `json:"path"`
	// Source 是本机源文件路径（只读取该文件对应区间；**绝不修改**）。
	Source string `json:"source"`
	// FromParity 表示**从 erasure parity 自愈**（无需外部源；卷须启用 erasure）。
	// 与 Source/SourceURL 互斥（三者只能给一个）。
	FromParity bool `json:"from_parity,omitempty"`
	// SourceURL 是远端直链（本地无原件时用）：**只允许 https + 命中服务端
	// `repair_source_allow_hosts` 白名单**，且必须支持区间读取（否则拒绝，绝不整文件下载）。
	// 与 Source 互斥（同时给 ⇒ 400）。
	SourceURL string `json:"source_url"`
	// BackupDir 是备份根目录（必填；**空 = 拒绝修复**，防「无备份就动数据」）。
	BackupDir string `json:"backup_dir"`
	// DryRun 为 true 时只报告计划（默认 false 以保持与其他写接口一致；CLI 默认传 true）。
	DryRun bool `json:"dry_run"`
}

// chunkRepairHandler 处理 POST /api/volumes/{name}/repair-chunks。
func (h *Handlers) chunkRepairHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" || h.volSet == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缺少卷名"}, http.StatusBadRequest)
		return
	}
	var req chunkRepairRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MiB
	if derr := json.NewDecoder(r.Body).Decode(&req); derr != nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": msgInvalidRequestBody},
			http.StatusBadRequest)
		return
	}
	if req.Path == "" {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缺少 path"}, http.StatusBadRequest)
		return
	}
	be := h.volSet.External(name)
	rep, ok := any(be).(registry.ChunkRepairer)
	if !ok || rep == nil {
		sendJSONResponse(w, map[string]any{"success": false,
			"message": "该卷不支持只修缺失分块（不支持，非无异常）"}, http.StatusNotImplemented)
		return
	}
	if !req.DryRun && req.BackupDir == "" {
		// fail-closed：没有备份目录就不允许写（用户要求「原始文件不能丢失」）。
		sendJSONResponse(w, map[string]any{"success": false,
			"message": "backup_dir 必填（修复前必须先备份 meta 与分块计划）"}, http.StatusBadRequest)
		return
	}
	given := 0
	for _, set := range []bool{req.Source != "", req.SourceURL != "", req.FromParity} {
		if set {
			given++
		}
	}
	if given > 1 {
		sendJSONResponse(w, map[string]any{"success": false,
			"message": "source / source_url / from_parity 三者只能给一个"}, http.StatusBadRequest)
		return
	}
	rel := userRelForRequest(r, req.Path)
	out, err := repairChunksFromRequest(h, r, req, rel, rep)
	if err != nil {
		// 远端源参数不可用属**调用方错误**（URL/协议/白名单）⇒ 400，不能伪装成服务端故障。
		status, msg := repairErrorStatus(err)
		sendJSONResponse(w, map[string]any{"success": false, "message": msg, "error": err.Error()}, status)
		return
	}
	// **闭环事项**：修复成功（已修块 >0 且无残留）时把对应的 `blob_chunk_missing` 标记为已处置，
	// 否则运维还得手工 `issues-resolve`（修复与事项脱节 = 清单永远不收敛）。
	h.resolveChunkMissingIssue(r.Context(), name, rel, out)
	// 业务审计（R35-b）：修复是**写数据**的动作，必须留痕（谁、哪卷、哪文件、修了几块）。
	h.RecordAudit(r.Context(), AuditEvent{
		Action: auditActionChunkRepair, ObjectType: "file", Object: name + ":" + rel,
		Result: AuditResultSuccess,
		Detail: "dry_run=" + strconv.FormatBool(req.DryRun) + " backup=" + req.BackupDir,
	})
	sendJSONResponse(w, map[string]any{"success": true, "report": out}, http.StatusOK)
}

// resolveChunkMissingIssue 在修复成功后闭环 `blob_chunk_missing` 事项（nil 安全）。
//
// 只在「确有修复 + 无残留」时闭环：部分成功/未修任何块都不算解决（清单必须反映真实状态）。
func (h *Handlers) resolveChunkMissingIssue(ctx context.Context, volume, rel string, rep registry.ChunkRepairReport) {
	if h == nil || h.issueCenter == nil || rep.DryRun {
		return
	}
	if len(rep.Repaired) == 0 || len(rep.StillMissing) > 0 {
		return
	}
	mgr := h.issueCenter.Manager()
	if mgr == nil {
		return
	}
	id := issues.ItemID(issues.KindBlobChunkMissing, volume, rel)
	if mgr.Resolve(id, "已通过 repair-chunks 修复（repaired="+strconv.Itoa(len(rep.Repaired))+"）") {
		slog.Info("缺失分块修复成功，事项已闭环", "volume", volume, "rel", rel, "issue", id)
	}
}

// repairErrorStatus 把修复失败映射为 (状态码, 文案)：调用方前置条件 ⇒ 400，其余 500。
//
// 抽成纯函数（控 gocognit）：与远端源非法同类的「卷未启用 erasure」也是**调用方前置条件**，
// 不应伪装成服务端故障（真机 2026-12-06：`--from-parity` 在非 erasure 卷上返回 500）。
func repairErrorStatus(err error) (int, string) {
	if errors.Is(err, secretdata.ErrRepairSourceInvalid) || errors.Is(err, secretdata.ErrParityRepairUnavailable) {
		return http.StatusBadRequest, "修复分块失败"
	}
	return http.StatusInternalServerError, "修复分块失败"
}

// repairChunksFromRequest 按请求形态选择修复来源（本机文件 / 远端直链）。
//
// 远端源需要后端实现 `registry.ChunkURLRepairer`（未实现 ⇒ 501，不静默降级成本地路径修复）。
func repairChunksFromRequest(h *Handlers, r *http.Request, req chunkRepairRequest, rel string,
	rep registry.ChunkRepairer) (registry.ChunkRepairReport, error) {
	if req.FromParity {
		pr, ok := any(rep).(registry.ChunkParityRepairer)
		if !ok || pr == nil {
			return registry.ChunkRepairReport{}, fmt.Errorf("该卷后端不支持从 parity 修复（501）: %w", syncpkg.ErrUnsupported)
		}
		return pr.RepairChunksFromParity(r.Context(), rel, req.BackupDir, req.DryRun)
	}
	if req.SourceURL == "" {
		return rep.RepairChunksFromLocalSource(r.Context(), rel, req.Source, req.BackupDir, req.DryRun)
	}
	ur, ok := any(rep).(registry.ChunkURLRepairer)
	if !ok || ur == nil {
		return registry.ChunkRepairReport{}, fmt.Errorf("该卷后端不支持远端源修复（501）: %w", syncpkg.ErrUnsupported)
	}
	return ur.RepairChunksFromURL(r.Context(), rel, req.SourceURL, repairSourceAllowHosts(h), req.BackupDir, req.DryRun)
}

// repairSourceAllowHosts 读取远端源主机白名单（配置默认空 = 禁用远端源，fail-closed）。
func repairSourceAllowHosts(h *Handlers) []string {
	if h.cfgPtr == nil {
		return nil
	}
	return h.cfgPtr.Load().RepairSourceAllowHosts
}

// userRelForRequest 把客户端给的路径归一为**服务端索引键**（`<owner>/user/<rel>`）。
//
// 客户端习惯用 `jav/...`（owner 由认证派生）；索引键是 `<owner>/user/jav/...`。
// 已是 `<owner>/user/...` 形态时原样返回（幂等）。
func userRelForRequest(r *http.Request, p string) string {
	owner := normalizeOwner(ownerFromRequest(r))
	rel := strings.Trim(strings.TrimPrefix(p, "/"), "/")
	prefix := owner + "/user/"
	switch {
	case strings.HasPrefix(rel, prefix):
		return rel
	case strings.HasPrefix(rel, "user/"):
		return owner + "/" + rel
	default:
		return prefix + rel
	}
}

// ===== 缺失分块事项的自动修复执行器（2026-12-06；见本节注释）======

// chunk_repair_exec.go：缺失分块事项的**自动修复执行器**（2026-12-06）。
//
// 事项 `blob_chunk_missing` 过去恒为 needs_human（「没有源就没有数据」）。现在有第三条源：
// **erasure parity**（`repair-chunks --from-parity`）⇒ 配了备份目录的部署可以让引擎自动自愈，
// 失败达上限再转人工（与其它 kind 同一套重试/退避/审计）。
//
// 为什么放装配层：需要「卷后端能力 + 备份目录配置」等装配态；领域包不持有（R6）。

// chunkMissingAutoRepairEnabled 报告该卷的缺失分块是否可被**自动修复**：
// 配置了备份目录（非空）且卷后端实现了 parity 自愈能力。
func (h *Handlers) chunkMissingAutoRepairEnabled(volume string) bool {
	if h == nil || h.cfgPtr == nil || h.volSet == nil || volume == "" {
		return false
	}
	if h.cfgPtr.Load().RepairAutoBackupDir == "" {
		return false
	}
	be := h.volSet.External(volume)
	pr, ok := any(be).(registry.ChunkParityRepairer)
	return ok && pr != nil
}

// RepairChunkMissing 执行一次缺失分块修复（事项执行器入口；装配层注入 `issues.ExecutorDeps`）。
//
// 当前只用 parity 源（唯一不依赖外部源的自愈路径）：未配置备份目录/后端不支持 ⇒ 返回错误，
// 让引擎按重试策略推进，达上限转人工（绝不静默成功）。
func (h *Handlers) RepairChunkMissing(ctx context.Context, volume, rel string) error {
	if h == nil || h.volSet == nil || h.cfgPtr == nil {
		return fmt.Errorf("执行器未装配（缺卷集合或配置），无法修复")
	}
	backupDir := h.cfgPtr.Load().RepairAutoBackupDir
	if backupDir == "" {
		return fmt.Errorf("未配置 repair_auto_backup_dir（自动修复需先指定备份目录）")
	}
	be := h.volSet.External(volume)
	pr, ok := any(be).(registry.ChunkParityRepairer)
	if !ok || pr == nil {
		return fmt.Errorf("卷 %q 的后端不支持从 parity 自愈（未启用 erasure 或未实现该能力）", volume)
	}
	rep, err := pr.RepairChunksFromParity(ctx, rel, backupDir, false)
	if err != nil {
		return fmt.Errorf("从 parity 修复失败: %w", err)
	}
	if len(rep.StillMissing) > 0 {
		return fmt.Errorf("修复后仍有 %d 个分块缺失（需从外部源重传）", len(rep.StillMissing))
	}
	if len(rep.Repaired) == 0 {
		return fmt.Errorf("没有可修复的分块（可能已被清理或能力未生效）")
	}
	slog.Info("缺失分块已自动修复", "volume", volume, "rel", rel, "repaired", len(rep.Repaired))
	return nil
}
