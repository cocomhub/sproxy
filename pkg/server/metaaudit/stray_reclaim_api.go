// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// stray_reclaim_api.go：索引外 meta 回收的 HTTP 面（POST /api/volumes/{name}/reclaim-stray）。
//
// 为什么默认 dry-run：删 meta 不可逆（误删会让活文件变不可读）；写模式必须给 backup_dir
// （服务端先备份 meta blob 再删），并由装配层写业务审计。

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// strayReclaimRequest 是回收请求体。
type strayReclaimRequest struct {
	BackupDir string `json:"backup_dir,omitempty"`
	DryRun    *bool  `json:"dry_run,omitempty"`
}

// StrayReclaimHandler 处理 POST /api/volumes/{name}/reclaim-stray（装配层经适配器挂载）。
func (s *Service) StrayReclaimHandler(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "卷审计服务未装配"})
		return
	}
	name := r.PathValue("name")
	var req strayReclaimRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req) // 空体 ⇒ 全用默认（dry-run）
	}
	dry := true
	if req.DryRun != nil {
		dry = *req.DryRun
	}
	if !dry && req.BackupDir == "" {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false,
			"message": "backup_dir 必填（回收前必须先备份 meta blob）"})
		return
	}
	be := s.externalBackend(name)
	rc, ok := any(be).(registry.StrayMetaReclaimer)
	if !ok || rc == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"error": "该卷后端不支持回收索引外 meta（501）"})
		return
	}
	rep, err := rc.ReclaimStrayMetas(r.Context(), req.BackupDir, dry)
	if err != nil {
		httpjson.Send(w, http.StatusInternalServerError,
			map[string]any{"success": false, "message": "回收索引外 meta 失败", "error": err.Error()})
		return
	}
	if s.d.RecordAudit != nil {
		s.d.RecordAudit(r.Context(), "volume_reclaim_stray", name, fmt.Sprintf(
			"dry_run=%t candidates=%d reclaimed=%d chunks=%d bytes=%d",
			dry, rep.Candidates, rep.Reclaimed, rep.ChunksDeleted, rep.BytesFreed))
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "report": rep})
}

// OrphanReclaimHandler 处理 POST /api/volumes/{name}/reclaim-orphans（dry-run 默认）。
func (s *Service) OrphanReclaimHandler(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "卷审计服务未装配"})
		return
	}
	name := r.PathValue("name")
	var req strayReclaimRequest // 两个端点请求体同形（backup_dir + dry_run）
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	dry := true
	if req.DryRun != nil {
		dry = *req.DryRun
	}
	if !dry && req.BackupDir == "" {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false,
			"message": "backup_dir 必填（删除孤儿块前必须先落盘清单）"})
		return
	}
	be := s.externalBackend(name)
	rc, ok := any(be).(registry.OrphanChunkReclaimer)
	if !ok || rc == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"error": "该卷后端不支持回收孤儿块（501）"})
		return
	}
	rep, err := rc.ReclaimOrphanChunks(r.Context(), req.BackupDir, dry)
	if err != nil {
		httpjson.Send(w, http.StatusInternalServerError,
			map[string]any{"success": false, "message": "回收孤儿块失败", "error": err.Error()})
		return
	}
	if s.d.RecordAudit != nil {
		s.d.RecordAudit(r.Context(), "volume_reclaim_orphans", name, fmt.Sprintf(
			"dry_run=%t candidates=%d reclaimed=%d manifest=%s",
			dry, rep.Candidates, rep.Reclaimed, rep.Manifest))
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "report": rep})
}

// GCHandler 处理 POST /api/volumes/{name}/gc（显式触发一次卷内 GC：墓碑 meta + 孤儿块）。
func (s *Service) GCHandler(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "卷审计服务未装配"})
		return
	}
	name := r.PathValue("name")
	be := s.externalBackend(name)
	gc, ok := any(be).(registry.GarbageCollector)
	if !ok || gc == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"error": "该卷后端不支持 GC（501）"})
		return
	}
	deleted, err := gc.RunGC(r.Context())
	if err != nil {
		httpjson.Send(w, http.StatusInternalServerError,
			map[string]any{"success": false, "message": "卷 GC 失败", "error": err.Error()})
		return
	}
	if s.d.RecordAudit != nil {
		s.d.RecordAudit(r.Context(), "volume_gc", name, fmt.Sprintf("deleted=%d", deleted))
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "deleted": deleted})
}

// externalBackend 取卷后端（nil 安全）。
func (s *Service) externalBackend(name string) registry.ExternalBackend {
	if s == nil || s.d.VolSet == nil {
		return nil
	}
	set := s.d.VolSet()
	if set == nil {
		return nil
	}
	return set.External(name)
}
