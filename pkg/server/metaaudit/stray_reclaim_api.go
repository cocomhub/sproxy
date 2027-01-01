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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/asyncjob"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// strayReclaimRequest 是回收请求体。
type strayReclaimRequest struct {
	BackupDir string `json:"backup_dir,omitempty"`
	DryRun    *bool  `json:"dry_run,omitempty"`
}

// StrayReclaimHandler 处理 POST /api/volumes/{name}/reclaim-stray —— **异步**（全卷扫描 90s~数分钟）。
//
// 语义与 GC 一致：首次或 `?refresh=1` ⇒ 202 running；完成 ⇒ 200 `{report}`；失败 ⇒ 503。
func (s *Service) StrayReclaimHandler(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "卷审计服务未装配"})
		return
	}
	name := r.PathValue("name")
	req, dry, ok := decodeReclaimRequest(w, r, "backup_dir 必填（回收前必须先备份 meta blob）")
	if !ok {
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	key := s.volumeJobKey(owner, name)
	be := s.externalBackend(owner, name)
	rc, ok := any(be).(registry.StrayMetaReclaimer)
	if !ok || rc == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"error": "该卷后端不支持回收索引外 meta（501）"})
		return
	}
	job := s.strayReclaimJobFor(key)
	run := func(ctx context.Context) (registry.StrayReclaimReport, error) {
		rep, err := rc.ReclaimStrayMetas(ctx, req.BackupDir, dry)
		if err == nil && s.d.RecordAudit != nil {
			s.d.RecordAudit(ctx, "volume_reclaim_stray", name, fmt.Sprintf(
				"dry_run=%t candidates=%d reclaimed=%d chunks=%d bytes=%d",
				dry, rep.Candidates, rep.Reclaimed, rep.ChunksDeleted, rep.BytesFreed))
		}
		return rep, err
	}
	runReclaimJob(w, r, job, s.d.Logger, "回收索引外 meta",
		func() error { return s.maint.begin(key, "reclaim-stray") },
		wrapMaintenance(&s.maint, key, run),
		func(rep registry.StrayReclaimReport) any { return rep })
}

// OrphanReclaimHandler 处理 POST /api/volumes/{name}/reclaim-orphans —— **异步**（同 stray）。
func (s *Service) OrphanReclaimHandler(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "卷审计服务未装配"})
		return
	}
	name := r.PathValue("name")
	req, dry, ok := decodeReclaimRequest(w, r, "backup_dir 必填（删除孤儿块前必须先落盘清单）")
	if !ok {
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	key := s.volumeJobKey(owner, name)
	be := s.externalBackend(owner, name)
	rc, ok := any(be).(registry.OrphanChunkReclaimer)
	if !ok || rc == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"error": "该卷后端不支持回收孤儿块（501）"})
		return
	}
	job := s.orphanReclaimJobFor(key)
	run := func(ctx context.Context) (registry.OrphanReclaimReport, error) {
		rep, err := rc.ReclaimOrphanChunks(ctx, req.BackupDir, dry)
		if err == nil && s.d.RecordAudit != nil {
			s.d.RecordAudit(ctx, "volume_reclaim_orphans", name, fmt.Sprintf(
				"dry_run=%t candidates=%d reclaimed=%d manifest=%s",
				dry, rep.Candidates, rep.Reclaimed, rep.Manifest))
		}
		return rep, err
	}
	runReclaimJob(w, r, job, s.d.Logger, "回收孤儿块",
		func() error { return s.maint.begin(key, "reclaim-orphans") },
		wrapMaintenance(&s.maint, key, run),
		func(rep registry.OrphanReclaimReport) any { return rep })
}

// maxReclaimBodyBytes 是回收请求体上限（结构极小，仅 backup_dir/dry_run）。
const maxReclaimBodyBytes = 1 << 10

// decodeReclaimRequest 解析回收请求（两端点同形）并校验「写模式必须给备份目录」。
//
// 请求体严格校验（销毁性操作入口）：
//   - 空体 ⇒ 全用默认（dry-run，安全默认）；
//   - 未知字段 / 畸形 JSON / 尾随多余内容 ⇒ 400（不得静默退回默认或忽略错误）；
//   - 读至 EOF 触发 SproxySig bodyValidator 哈希比对，失败 ⇒ 400。
func decodeReclaimRequest(w http.ResponseWriter, r *http.Request, needBackupMsg string) (strayReclaimRequest, bool, bool) {
	var req strayReclaimRequest
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxReclaimBodyBytes)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if derr := dec.Decode(&req); derr != nil && !errors.Is(derr, io.EOF) {
			httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体非法"})
			return req, true, false
		}
		if derr := dec.Decode(&struct{}{}); derr != io.EOF {
			httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体含多余内容"})
			return req, true, false
		}
		if verr := httpx.DrainAndVerifyBody(r); verr != nil {
			httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体校验失败"})
			return req, true, false
		}
	}
	dry := true
	if req.DryRun != nil {
		dry = *req.DryRun
	}
	if !dry && req.BackupDir == "" {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": needBackupMsg})
		return req, dry, false
	}
	return req, dry, true
}

// runReclaimJob 是「异步回收」的通用执行与回包（两个端点共用；泛型避免重复）。
//
// 语义与 GC 一致：首次或 `?refresh=1` ⇒ 202 running；完成 ⇒ 200 `{report}`；失败 ⇒ 503。
func runReclaimJob[T any](w http.ResponseWriter, r *http.Request, job *asyncjob.Job[T], logger *slog.Logger,
	name string, begin func() error, run func(context.Context) (T, error), render func(T) any) {
	st := job.Snapshot()
	refresh := r.URL.Query().Get("refresh") == "1"
	// 只在**真正要启动**时占位：否则「查询已完成结果」的请求会永久占住卷级互斥。
	started := refresh || (!st.Running && st.StartedAt.IsZero())
	if started {
		if berr := begin(); berr != nil {
			httpjson.Send(w, http.StatusConflict, map[string]any{"success": false, "message": berr.Error()})
			return
		}
		job.Start(name, run, logger)
		st = job.Snapshot()
	}
	// 同 Handler/OrphansHandler：受理了启动就按 202 回（快完成的任务会抢在 Snapshot 前收尾，
	// 只看 Running 会偶发回 200，与「首次/refresh=1 ⇒ 202」契约不符）。
	if started || st.Running {
		httpjson.Send(w, http.StatusAccepted, map[string]any{"success": true, "state": "running",
			"started_at": st.StartedAt.UTC().Format(time.RFC3339)})
		return
	}
	if st.Err != "" {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "state": "failed", "message": st.Err})
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]any{
		"success": true, "state": "done", "report": render(st.Result),
		"ended_at": st.EndedAt.UTC().Format(time.RFC3339),
	})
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
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	key := s.volumeJobKey(owner, name)
	be := s.externalBackend(owner, name)
	gc, ok := any(be).(registry.GarbageCollector)
	if !ok || gc == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"error": "该卷后端不支持 GC（501）"})
		return
	}
	job := s.gcJobFor(key)
	st := job.Snapshot()
	refresh := r.URL.Query().Get("refresh") == "1"
	if refresh || (!st.Running && st.StartedAt.IsZero()) {
		if berr := s.maint.begin(key, "gc"); berr != nil {
			httpjson.Send(w, http.StatusConflict, map[string]any{"success": false, "message": berr.Error()})
			return
		}
		job.Start("卷 GC", wrapMaintenance(&s.maint, key, func(ctx context.Context) (int, error) {
			n, err := gc.RunGC(ctx)
			if err == nil && s.d.RecordAudit != nil {
				s.d.RecordAudit(ctx, "volume_gc", name, fmt.Sprintf("deleted=%d", n))
			}
			return n, err
		}), s.d.Logger)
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
func (s *Service) externalBackend(owner, name string) registry.ExternalBackend {
	if s == nil || s.d.VolSet == nil {
		return nil
	}
	set := s.d.VolSet()
	if set == nil {
		return nil
	}
	return set.ExternalFor(owner, name)
}
