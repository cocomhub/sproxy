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

// metaAuditRunner 返回一次元数据审计的执行闭包：审计完成后把「分块缺失」登记为事项
// （needs_human）——否则清单只存在于本次响应里，运维在 `/api/issues` 看不到「哪些文件
// 需要重传」（2026-12-04 真机：28 个文件）。抽成方法以免 `Handler` 的认知复杂度超限。
func (s *Service) metaAuditRunner(name string, a syncpkg.MetaAuditor) func(context.Context) (syncpkg.MetaAuditReport, error) {
	return func(ctx context.Context) (syncpkg.MetaAuditReport, error) {
		rep, aerr := a.AuditMeta(ctx)
		if aerr == nil {
			s.reportMissingChunkIssues(name, rep)
		}
		return rep, aerr
	}
}

// metaAuditHandler 是 GET /api/volumes/{name}/meta-audit 的实体。
//
// 只读审计元数据层（file/dir meta 可解密性、墓碑数、存活 meta 引用的分块是否齐全），
// 用于**跑 GC 清理墓碑前**确认元数据健康。异步语义与孤儿审计一致：
// 首次/`?refresh=1` ⇒ 202 running；完成 ⇒ 200 + report；失败 ⇒ 503；不支持 ⇒ 501。
func (s *Service) Handler(w http.ResponseWriter, r *http.Request) {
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
	a := syncpkg.AssertMetaAuditor(fsys)
	if a == nil {
		httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false,
			"message": "该卷不支持元数据审计（不支持，非无异常）"})
		return
	}
	job := s.metaAuditJobFor(s.volumeJobKey(owner, name))
	refresh := r.URL.Query().Get("refresh") == "1"
	st := job.Snapshot()
	started := refresh || (!st.Running && st.StartedAt.IsZero())
	if started {
		job.Start("元数据审计", s.metaAuditRunner(name, a), s.d.Logger)
		st = job.Snapshot()
	}
	// 判据是「本次请求受理了启动」而不是「此刻还在跑」：审计快到在 `Start` 返回前就收尾时
	// `st.Running` 已为 false —— 若只看 Running，`?refresh=1` 会偶发回 200（或失败 503），
	// 与契约（首次/`refresh=1` ⇒ 202 running）不符（CI Test Heavy Server(race) 曾命中）。
	if started || st.Running {
		httpjson.Send(w, http.StatusAccepted, map[string]any{"success": true, "state": "running",
			"started_at": st.StartedAt.UTC().Format(time.RFC3339)})
		return
	}
	if st.Err != "" {
		// 「不支持」与「审计失败」必须区分（契约：未支持 ≠ 无异常，也 ≠ 故障）：
		// 装饰链**静态声明**了 `AuditMeta`（转发），内层后端没实现时调用返回
		// `sync.ErrUnsupported` ⇒ 这里映射 501（而不是 503），否则运维会以为是
		// 临时故障而反复重试一个永远不会成功的卷。
		if errors.Is(st.ErrValue, syncpkg.ErrUnsupported) {
			httpjson.Send(w, http.StatusNotImplemented, map[string]any{"success": false, "state": "failed",
				"message": "该卷不支持元数据审计（不支持，非无异常）"})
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
