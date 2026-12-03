// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// slo.go：SLO 错误预算配置段的数据模型。
package config

// SLOObjective 是单条 SLO 定义（滚动窗口内的目标成功率）。
//
// 语义（与 pkg/server/slo 的口径一致，改口径须同步两处）：
//   - Objective 是**目标成功率**（0.999 = 99.9%），不是允许失败率；
//   - Window 是滚动窗口（如 "720h" = 30 天），`0` ⇒ 30 天默认；
//   - Steps 是窗口分桶数，`0` ⇒ 720（30 天 ⇒ 1 小时/桶）。
//
// 为什么需要它：Apdex 与 p99 直方图能回答「现在好不好」，回答不了「**还剩多少失败额度**」
// ——后者才是发布前置条件（预算耗尽 ⇒ 停止发布）。见 docs/api.md §SLO 错误预算。
type SLOObjective struct {
	// Name 是 SLO 标识（指标标签 + 告警文本用；全局唯一）。
	Name string `yaml:"name" mapstructure:"name"`
	// Objective 是目标成功率（0 < Objective < 1，如 0.999）。
	Objective float64 `yaml:"objective" mapstructure:"objective"`
	// Window 是滚动窗口（Go duration；`0` ⇒ 30 天）。
	Window string `yaml:"window" mapstructure:"window"`
	// Steps 是分桶数（`0` ⇒ 720；上限 10000）。
	Steps int `yaml:"steps" mapstructure:"steps"`
}

// SLOConfig 是 SLO 配置段。空 objectives ⇒ 不装配（请求热路径零成本）。
type SLOConfig struct {
	// Objectives 是 SLO 列表。任一非法（缺 name / objective 越界 / 重名 / steps 超限）
	// 都会**启动期 fail-closed 拒绝**——与 B4/B9 同族：不允许「配了但永不生效」。
	Objectives []SLOObjective `yaml:"objectives" mapstructure:"objectives"`
}
