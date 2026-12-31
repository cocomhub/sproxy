// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// usage_wiring.go 是计量报告的**装配**（Phase 6：HTTP 面已归域 pkg/server/ops）。
//
// 留在这里的是装配态部分：默认卷句柄、Metrics 的用量回调、统一调度器的周期 Flush。
// 端点本身（`GET /api/usage/report`）在 `pkg/server/ops/usage_report.go`。

import (
	"context"
	"log/slog"

	"github.com/cocomhub/sproxy/pkg/server/ops"
	"github.com/cocomhub/sproxy/pkg/server/scheduler"
)

// usageReport 返回计量报告端点载体（窄能力：台账 / 管理员判定 / 租户列举）。
func (h *Handlers) usageReport() *ops.UsageReport {
	return ops.NewUsageReport(ops.UsageReportDeps{
		Store:         func() *ops.UsageStore { return h.usageStore },
		IsAdmin:       h.isUsageAdmin,
		ListTenantIDs: h.listTenantIDs,
	})
}

// isUsageAdmin 判定请求主体是否为计量报告管理员（与 /api/credentials 同源：账号级
// Key.Role==RoleAdmin；api_keys 模式合成的最小 Principal 恒 user → 非管理员）。
func (h *Handlers) isUsageAdmin(actor string) bool {
	return actor != "" && h.credentials.GetRole(actor) == "admin"
}

// usageRel 是计量台账在**默认卷**内的相对目录（<默认卷根>/meta/usage）。
// 台账本身经默认卷句柄读写（卷决定是否加密 + 封印判定），此常量仅表达布局。
const usageRel = "meta/usage"

// setupUsageReport 装配计量报告（RegisterRoutes 调用）：
//   - usage.enabled=false（缺省）→ 不装配（ops.UsageStore 保持 nil，端点 400 零回归）；
//   - 启用 → 懒建 ops.UsageStore（默认卷句柄 + usageRel 相对目录，载入历史）、
//     Metrics.usageRecorder 转发、scheduler 周期 Flush（interval>0）；
//   - 落盘失败仅记 Warn（内存仍可读，降级为不持久）。
func (h *Handlers) setupUsageReport(cfg *Config, log *slog.Logger) {
	if !cfg.Usage.Enabled {
		return
	}
	if h.globalRoot == nil {
		log.Warn("计量报告启用但默认卷根不可用，降级为纯内存", "usage_rel", usageRel)
	}
	// 台账经**默认卷句柄**落盘：卷自己决定是否加密（使用方不理解是否加密卷），
	// 并天然继承封印判定。
	store := ops.NewUsageStore(h.globalRoot, usageRel, log.With("component", "usage"))
	h.usageStore = store
	if h.metrics != nil {
		h.metrics.SetUsageRecorder(func(owner, kind string, n int64) {
			store.RecordUsage(owner, kind, n)
		})
	}
	if cfg.Usage.Interval > 0 {
		if h.scheduler == nil {
			h.scheduler = scheduler.NewScheduler(log.With("component", "scheduler"))
		}
		if regErr := h.scheduler.Register(scheduler.Task{
			Name:     "usage-flush",
			Interval: cfg.Usage.Interval,
			Run: func(context.Context) {
				if err := store.Flush(); err != nil {
					log.Warn("用量周期落盘失败（内存仍可读）", "error", err.Error())
				}
			},
		}); regErr != nil {
			log.Error("usage-flush 任务注册失败，跳过周期落盘", "error", regErr.Error())
		}
	}
}
