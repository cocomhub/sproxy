// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// metaaudit_wiring.go 是卷审计面（元数据审计 / 孤儿审计）在**装配根**的接线。
// 实现已下放到 `pkg/server/metaaudit`（P3）；该包**自持**作业表（领域内数据领域自持）。

import (
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/server/metaaudit"
	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ensureMetaAuditService 惰性构造卷审计服务（路由注册期调用）。
func (h *Handlers) ensureMetaAuditService() *metaaudit.Service {
	if h.metaAuditSvc == nil {
		h.metaAuditSvc = metaaudit.New(metaaudit.Deps{
			VolSet:      func() *registry.Set { return h.volSet },
			IssueCenter: func() *issues.Center { return h.issueCenter },
			Scheduler:   func() *scheduler.Scheduler { return h.scheduler },
			Logger:      h.logger,
			Log:         h.log,
			// 缺失分块能否自动修复（配置了备份目录 + 后端有 parity 自愈能力）。
			ChunkRepairEnabled: h.chunkMissingAutoRepairEnabled,
		})
	}
	return h.metaAuditSvc
}

// metaAuditRoute / orphansRoute 是**路由适配函数**：把它们挂在文件域路由表里
// （`routes_files.go`），从而继承文件域的分组/包装语义（否则会命中
// `internal: route not in file group` —— E2E 冒烟测试实测）。
//
// 不是薄封装（纪律 11）：这里做了「惰性构造服务 → 委派域方法」的适配。
func metaAuditRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureMetaAuditService().Handler(w, r)
}

func orphansRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureMetaAuditService().OrphansHandler(w, r)
}

// RegisterMetaAuditTask 把周期元数据审计注册到调度器（间隔 <=0 或未装配 ⇒ 直接返回 nil）。
//
// 实现已下放 `pkg/server/metaaudit`；此处保留同名入口是为了装配层（`cmd/sproxy`）调用点零改动
// —— 转发的目标是**服务实例方法**（不是同包内部函数），不属纪律 11 所禁的薄封装。
func (h *Handlers) RegisterMetaAuditTask(interval time.Duration) error {
	return h.ensureMetaAuditService().RegisterMetaAuditTask(interval)
}
