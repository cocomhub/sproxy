// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

// api.go：「只修复缺失分块」HTTP 面（2026-12-04）。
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
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/api"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// auditActionChunkRepair 是「只修缺失分块」的业务审计动作名（R35-b）。
const auditActionChunkRepair = "chunk_repair"

// chunkRepairRequest 是 POST /api/volumes/{name}/repair-chunks 的请求体。
// chunkRepairRequest 是请求体的线上契约别名（唯一定义在 pkg/api.ChunkRepairRequest）。
type chunkRepairRequest = api.ChunkRepairRequest

// chunkRepairHandler 处理 POST /api/volumes/{name}/repair-chunks。
func (s *Service) ChunkRepairHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" || s.volSet == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缺少卷名"}, http.StatusBadRequest)
		return
	}
	req, reqOK := decodeChunkRepairRequest(w, r)
	if !reqOK {
		return
	}
	owner := storage.NormalizeOwner(s.ownerFor(r))
	be := s.volSet.ExternalFor(owner, name)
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
	for _, set := range []bool{req.Source != "", req.SourceURL != "", req.FromParity, req.FromVolumeCopy} {
		if set {
			given++
		}
	}
	if given > 1 {
		sendJSONResponse(w, map[string]any{"success": false,
			"message": "source / source_url / from_parity / from_volume_copy 只能给一个"}, http.StatusBadRequest)
		return
	}
	rel, relOK := s.repairRelForRequest(w, r, req.Path)
	if !relOK {
		return
	}
	out, err := repairChunksFromRequest(s, r, req, rel, rep)
	if err != nil {
		// 远端源参数不可用属**调用方错误**（URL/协议/白名单）⇒ 400，不能伪装成服务端故障。
		status, msg := repairErrorStatus(err)
		sendJSONResponse(w, map[string]any{"success": false, "message": msg, "error": err.Error()}, status)
		return
	}
	// **闭环事项**：修复成功（已修块 >0 且无残留）时把对应的 `blob_chunk_missing` 标记为已处置，
	// 否则运维还得手工 `issues-resolve`（修复与事项脱节 = 清单永远不收敛）。
	s.ResolveChunkMissingIssue(r.Context(), name, rel, out)
	// 业务审计（R35-b）：修复是**写数据**的动作，必须留痕（谁、哪卷、哪文件、修了几块）。
	s.recordAudit(r.Context(), Event{
		Action: auditActionChunkRepair, ObjectType: "file", Object: name + ":" + rel,
		Result: auditResultSuccess,
		Detail: "dry_run=" + strconv.FormatBool(req.DryRun) + " backup=" + req.BackupDir,
	})
	sendJSONResponse(w, map[string]any{"success": true, "report": out}, http.StatusOK)
}

// decodeChunkRepairRequest 严格解析修复请求体并读至 EOF（失败已回包）。
func decodeChunkRepairRequest(w http.ResponseWriter, r *http.Request) (chunkRepairRequest, bool) {
	var req chunkRepairRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MiB
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（销毁性写模式入口）
	if derr := dec.Decode(&req); derr != nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": msgInvalidRequestBody},
			http.StatusBadRequest)
		return req, false
	}
	if derr := dec.Decode(&struct{}{}); derr != io.EOF {
		sendJSONResponse(w, map[string]any{"success": false, "message": msgInvalidRequestBody},
			http.StatusBadRequest)
		return req, false
	}
	// 读至 EOF 触发 SproxySig bodyValidator 哈希比对（Decode 不保证读到 EOF）。
	if derr := httpx.DrainAndVerifyBody(r); derr != nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": msgInvalidRequestBody},
			http.StatusBadRequest)
		return req, false
	}
	if req.Path == "" {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缺少 path"}, http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// repairRelForRequest 归一并校验修复目标路径（拒绝父段/内部保留前缀）。
func (s *Service) repairRelForRequest(w http.ResponseWriter, r *http.Request, p string) (string, bool) {
	rel := s.userRelForRequest(r, p)
	if hasParentPathSegment(p) || hasParentPathSegment(rel) {
		sendJSONResponse(w, map[string]any{"success": false, "message": "无效的 path"}, http.StatusBadRequest)
		return "", false
	}
	if _, err := pathguard.ValidateFilePath(rel); err != nil || pathguard.HasServiceInternalPrefix(rel) {
		sendJSONResponse(w, map[string]any{"success": false, "message": "无效的 path"}, http.StatusBadRequest)
		return "", false
	}
	return rel, true
}

// hasParentPathSegment 报告路径是否含 `..` 段（不依赖 Clean，避免被归一后绕过）。
func hasParentPathSegment(p string) bool {
	return slices.Contains(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }), "..")
}

// resolveChunkMissingIssue 在修复成功后闭环 `blob_chunk_missing` 事项（nil 安全）。
//
// 只在「确有修复 + 无残留」时闭环：部分成功/未修任何块都不算解决（清单必须反映真实状态）。
func (s *Service) ResolveChunkMissingIssue(ctx context.Context, volume, rel string, rep registry.ChunkRepairReport) {
	if s == nil || s.issueCenter == nil || rep.DryRun {
		return
	}
	if len(rep.Repaired) == 0 || len(rep.StillMissing) > 0 {
		return
	}
	mgr := s.issueCenter.Manager()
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
func repairChunksFromRequest(h *Service, r *http.Request, req chunkRepairRequest, rel string,
	rep registry.ChunkRepairer) (registry.ChunkRepairReport, error) {
	if req.FromVolumeCopy {
		return repairViaVolumeCopy(rep, r.Context(), rel, req)
	}
	if req.FromParity {
		pr, ok := any(rep).(registry.ChunkParityRepairer)
		if !ok || pr == nil {
			return registry.ChunkRepairReport{}, fmt.Errorf("该卷后端不支持从 parity 修复（501）: %w", syncpkg.ErrUnsupported)
		}
		return pr.RepairChunksFromParity(r.Context(), rel, req.BackupDir, req.DryRun)
	}
	if req.SourceURL == "" && req.Source == "" {
		// 未指定任何源 ⇒ **自动**先试卷内同内容副本（成本最低：零外部依赖）；无副本才回落本地源
		// （保持既有报错语义：此时会明确报「未提供源文件路径」）。
		if out, tried, cerr := autoVolumeCopy(rep, r.Context(), rel, req); tried {
			return out, cerr
		}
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

// autoVolumeCopy 在「调用方没指定任何源」时先试卷内副本。
//
// 返回 (报告, 是否已处理, 错误)：tried=false ⇒ 后端不支持该能力或卷内无副本，调用方回落本地源。
func autoVolumeCopy(rep registry.ChunkRepairer, ctx context.Context, rel string,
	req chunkRepairRequest) (registry.ChunkRepairReport, bool, error) {
	cr, ok := any(rep).(registry.ChunkVolumeCopyRepairer)
	if !ok || cr == nil {
		return registry.ChunkRepairReport{}, false, nil
	}
	out, err := cr.RepairChunksFromVolumeCopy(ctx, rel, req.BackupDir, req.DryRun)
	if err == nil || !errors.Is(err, secretdata.ErrNoVolumeCopy) {
		return out, true, err
	}
	slog.Info("卷内无同内容副本，回落其它修复来源", "rel", rel)
	return registry.ChunkRepairReport{}, false, nil
}

// repairViaVolumeCopy 用卷内同内容副本修复（后端未实现该能力 ⇒ 501，不静默降级）。
func repairViaVolumeCopy(rep registry.ChunkRepairer, ctx context.Context, rel string,
	req chunkRepairRequest) (registry.ChunkRepairReport, error) {
	cr, ok := any(rep).(registry.ChunkVolumeCopyRepairer)
	if !ok || cr == nil {
		return registry.ChunkRepairReport{}, fmt.Errorf("该卷后端不支持「卷内副本」修复（501）: %w", syncpkg.ErrUnsupported)
	}
	return cr.RepairChunksFromVolumeCopy(ctx, rel, req.BackupDir, req.DryRun)
}

// repairSourceAllowHosts 读取远端源主机白名单（空 = 禁用远端源，fail-closed）。
func repairSourceAllowHosts(s *Service) []string {
	if s.cfgPtr == nil {
		return nil
	}
	return s.cfgPtr.Load().RepairSourceAllowHosts
}

// userRelForRequest 把客户端给的路径归一为**服务端索引键**（`<owner>/user/<rel>`）。
//
// 客户端习惯用 `jav/...`（owner 由认证派生）；索引键是 `<owner>/user/jav/...`。
// 已是 `<owner>/user/...` 形态时原样返回（幂等）。
func (s *Service) userRelForRequest(r *http.Request, p string) string {
	owner := storage.NormalizeOwner(s.ownerFor(r))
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

// 缺失分块事项的自动修复：逻辑在 pkg/server/chunkrepair，此处只做窄依赖委托。
// chunkRepairDeps 组装子包需要的窄依赖（卷集合 + 配置）。
func (s *Service) buildDeps() Deps {
	return Deps{
		VolSet: func() *registry.Set {
			if s == nil {
				return nil
			}
			return s.volSet
		},
		Cfg: func() *config.Config {
			// nil 安全：Service 可能以零值构造（测试/降级路径）。
			// 不加这层的话 `s.cfgPtr.Load()` 在 cfgPtr==nil 时 panic，
			// 而调用方（Enabled/Execute）本就把 nil 配置当「未装配」处理。
			if s == nil || s.cfgPtr == nil {
				return nil
			}
			return s.cfgPtr.Load()
		},
	}
}

func (s *Service) ChunkMissingAutoRepairEnabled(volumeName string) bool { // 卷级自动修复能力
	if s == nil || s.cfgPtr == nil {
		return false
	}
	return Enabled(s.buildDeps(), volumeName)
}

// RepairChunkMissing 执行一次缺失分块修复（事项执行器入口）。
func (s *Service) RepairChunkMissing(ctx context.Context, volumeName, rel string) error {
	if s == nil || s.cfgPtr == nil {
		return fmt.Errorf("%w: 执行器未装配", issues.ErrNotApplicable)
	}
	return Execute(ctx, s.buildDeps(), volumeName, rel)
}
