// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// orphansHandler 是 GET /api/volumes/{name}/orphans 的实体。
//
// 行为（2026-11-20 起异步）：
//   - 首次调用 / `?refresh=1`：启动后台任务，返回 **202** `{state:"running"}`；
//   - 任务进行中：202 `{state:"running", started_at}`；
//   - 任务完成：**200** `{success:true, report:{...}}`；
//   - 任务失败：**503** `{success:false, message}`（可用 `refresh=1` 重试）；
//   - 卷不支持该能力：**501**（不得当作"无孤儿"✗）。
func (s *Service) OrphansHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" || s.volSet() == nil {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": "缺少卷名"})
		return
	}
	owner := requestOwner(r)
	fsys, ok := s.volSet().VolumeViewFor(owner, name, registry.ViewUser)
	if !ok || fsys == nil {
		httpjson.Send(w, http.StatusNotFound, map[string]any{"success": false, "message": "卷不存在或视图不可用"})
		return
	}
	a := syncpkg.AssertOrphanAuditor(fsys)
	if a == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"message": "该卷不支持孤儿审计（不支持，非无孤儿）"})
		return
	}
	job := s.orphanAuditJobFor(s.volumeJobKey(owner, name))
	if job == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "审计任务未装配"})
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	st := job.Snapshot()
	started := refresh || (!st.Running && st.StartedAt.IsZero())
	if started {
		job.Start("孤儿审计", func(ctx context.Context) (syncpkg.OrphanReport, error) {
			return a.OrphanChunks(ctx)
		}, s.d.Logger)
		st = job.Snapshot()
	}
	// 同 Handler：判据是「本次受理了启动」而非「此刻还在跑」（快完成的审计会抢在
	// Snapshot 前收尾 ⇒ 只看 Running 会偶发回 200，与「首次/refresh=1 ⇒ 202」契约不符）。
	if started || st.Running {
		httpjson.Send(w, http.StatusAccepted, map[string]any{"success": true, "state": "running",
			"started_at": st.StartedAt.UTC().Format(time.RFC3339)})
		return
	}
	if st.Err != "" {
		// 「不支持」与「审计失败」必须区分（与 `Handler` 元数据审计同一判据）：
		// `VolumeView` 恒套装饰链、装饰器**静态声明** `OrphanChunks`（转发），内层后端没实现时
		// 调用返回 `sync.ErrUnsupported` ⇒ 这里映射 501（否则上面 `a == nil` 的 501 分支是死代码，
		// 不支持的卷会被当 503 故障反复重试）。
		if errors.Is(st.ErrValue, syncpkg.ErrUnsupported) {
			httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false, "state": "failed",
				"message": "该卷不支持孤儿审计（不支持，非无孤儿）"})
			return
		}
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "state": "failed", "message": st.Err})
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "state": "done",
		"started_at": st.StartedAt.UTC().Format(time.RFC3339),
		"ended_at":   st.EndedAt.UTC().Format(time.RFC3339),
		"report":     st.Result})
}

// jobFor 取（或惰性创建）某 key 的后台审计任务。同一进程内按 key **单飞**。
//
// 容器已抽到 `pkg/server/jobreg`（装配根瘦身 P2）：本方法只做 nil 兜底与转发，
// 让两个审计域（孤儿 / 元数据）在搬包时不必再依赖 `*Handlers` 的私有字段。
func (s *Service) jobFor(key string, mk func() any) any {
	return s.jobs.GetOrCreate(key, mk)
}

// orphanAuditJobFor 取某卷的孤儿审计任务（同卷单飞、结果缓存）。
func (s *Service) orphanAuditJobFor(name string) *orphanAuditJob {
	j, _ := s.jobFor(name+"|orphans", func() any { return &orphanAuditJob{} }).(*orphanAuditJob)
	return j
}

// gcJobFor 取某卷的 GC 任务（同卷单飞、结果缓存）。
//
// 为什么必须异步（真机 2026-12-09）：1091 容器的卷上一次 GC 实测 **5m0.0s**，
// 客户端 FileClient 默认 300s 超时 ⇒ 用户看到 `context deadline exceeded` 而服务端其实刚返回 200。
func (s *Service) gcJobFor(name string) *gcJob {
	j, _ := s.jobFor(name+"|gc", func() any { return &gcJob{} }).(*gcJob)
	return j
}

// strayReclaimJobFor / orphanReclaimJobFor 取某卷的回收任务（同卷单飞、结果缓存）。
func (s *Service) strayReclaimJobFor(name string) *strayReclaimJob {
	j, _ := s.jobFor(name+"|reclaim-stray", func() any { return &strayReclaimJob{} }).(*strayReclaimJob)
	return j
}

func (s *Service) orphanReclaimJobFor(name string) *orphanReclaimJob {
	j, _ := s.jobFor(name+"|reclaim-orphans", func() any { return &orphanReclaimJob{} }).(*orphanReclaimJob)
	return j
}

// metaAuditJobFor 取某卷的元数据审计任务（同卷单飞、结果缓存）。
func (s *Service) metaAuditJobFor(name string) *metaAuditJob {
	j, _ := s.jobFor(name+"|meta", func() any { return &metaAuditJob{} }).(*metaAuditJob)
	return j
}
