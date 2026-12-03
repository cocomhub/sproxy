// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// slo_wiring.go 是 SLO 错误预算的**唯一装配入口**（含配置 → 策略的唯一转换）。
//
// 设计（docs/api.md §SLO 错误预算）：
//   - `cfg.SLO.Objectives` 为空 ⇒ 不装配（`h.sloRegistry == nil` ⇒ 请求热路径零成本，
//     `Registry.Observe` 对 nil 是空操作）；
//   - 配置非法（window 无法解析 / objective 越界 / 重名 / steps 超限）⇒ panic 拒绝启动，
//     与 `assembleVolumes` / `buildCachePools` 同一策略：配置错误必须响亮，
//     不静默降级成「永不告警」——那正是 B4/B9 修的那类缺陷；
//   - 观测点只有一处：`metricsMiddleware`（与 requests_total/Apdex 同源，口径一致）。
//
// 为什么转换写在这里而不是 `pkg/server/config`：`config` 是纯数据定义包（不 import
// 任何计算/装配包），转换由装配层负责，依赖方向保持 config ← server → slo。

import (
	"fmt"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/alerts"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/slo"
)

// newSLORegistry 按配置构造 SLO 注册表；未配置返回 (nil, nil)。
//
// 返回 nil 是**有意的**：`Registry` 全部方法都对 nil 接收者安全（空操作），
// 消费方无需到处判空。
func newSLORegistry(cfg *config.Config) (*slo.Registry, error) {
	if cfg == nil || len(cfg.SLO.Objectives) == 0 {
		return nil, nil
	}
	policies := make([]slo.Policy, 0, len(cfg.SLO.Objectives))
	for i, o := range cfg.SLO.Objectives {
		window, err := parseSLOWindow(i, o)
		if err != nil {
			return nil, err
		}
		policies = append(policies, slo.Policy{
			Name:      o.Name,
			Objective: o.Objective,
			Window:    window,
			Steps:     o.Steps,
		})
	}
	// objective 区间 / steps 上限 / 重名的合法性由 slo.NewRegistry 统一判定
	// （单一事实源；此处不重复实现校验，避免两处口径漂移）。
	return slo.NewRegistry(policies)
}

// parseSLOWindow 把配置里的 duration 字符串转成 time.Duration（空 ⇒ 0，交由 slo 层归一）。
func parseSLOWindow(i int, o config.SLOObjective) (time.Duration, error) {
	if o.Window == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(o.Window)
	if err != nil {
		return 0, fmt.Errorf("slo.objectives[%d]（name=%q）window=%q 非法: %w", i, o.Name, o.Window, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("slo.objectives[%d]（name=%q）window=%q 不得为负", i, o.Name, o.Window)
	}
	return d, nil
}

// wireSLOAlertBudget 把 SLO 错误预算接到告警引擎（配置了 slo.objectives 时）。
//
// 映射在这里而不是 alerts 包里做：alerts 不 import slo（依赖方向：装配层负责跨域映射），
// 两边各自只知道自己的结构。
func (h *Handlers) wireSLOAlertBudget() {
	if h.alertEngine == nil || h.sloRegistry.Len() == 0 {
		return
	}
	h.alertEngine.SetSLOReader(func() []alerts.BudgetSnapshot {
		snaps := h.sloRegistry.Snapshots()
		out := make([]alerts.BudgetSnapshot, 0, len(snaps))
		for _, s := range snaps {
			out = append(out, alerts.BudgetSnapshot{
				Name:           s.Name,
				BurnRate:       s.BurnRate,
				RemainingRatio: s.RemainingRatio,
				Exhausted:      s.Exhausted(),
			})
		}
		return out
	})
}
