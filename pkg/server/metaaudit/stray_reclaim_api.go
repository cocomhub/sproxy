// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// stray_reclaim_api.go：索引外 meta 回收的 HTTP 面（POST /api/volumes/{name}/reclaim-stray）。
//
// 为什么默认 dry-run：删 meta 不可逆（误删会让活文件变不可读）；写模式必须给 backup_dir
// （服务端先备份 meta blob 再删），并由装配层写业务审计。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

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

// GCHandler 处理 POST /api/volumes/{name}/gc —— **异步**触发一次卷内 GC。
//
// 语义（与 meta-audit/orphans 一致）：首次或 `?refresh=1` ⇒ 202 running（后台跑）；
// 完成 ⇒ 200 `{deleted}`；失败 ⇒ 503。必须异步：真机 1091 容器一次 GC 实测 5 分钟，
// 同步响应会撞客户端 300s 超时（用户看到失败、服务端其实成功）。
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
	job := s.gcJobFor(name)
	st := job.Snapshot()
	refresh := r.URL.Query().Get("refresh") == "1"
	if refresh || (!st.Running && st.StartedAt.IsZero()) {
		job.Start("卷 GC", func(ctx context.Context) (int, error) {
			n, err := gc.RunGC(ctx)
			if err == nil && s.d.RecordAudit != nil {
				s.d.RecordAudit(ctx, "volume_gc", name, fmt.Sprintf("deleted=%d", n))
			}
			return n, err
		}, s.d.Logger)
		st = job.Snapshot()
	}
	if st.Running {
		httpjson.Send(w, http.StatusAccepted, map[string]any{"success": true, "state": "running",
			"started_at": st.StartedAt.UTC().Format(time.RFC3339)})
		return
	}
	if st.Err != "" {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "state": "failed", "message": st.Err})
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "state": "done", "deleted": st.Result,
		"ended_at": st.EndedAt.UTC().Format(time.RFC3339)})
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
