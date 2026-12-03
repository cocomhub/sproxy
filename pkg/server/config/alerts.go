// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// alerts.go：告警规则/告警引擎配置段的数据模型。
package config

import (
	"slices"
	"time"
)

// 告警事件源（单一事实源）。
//
// 值必须与 `pkg/server/alerts` 的分派点（事件挂点 + 轮询）**一一对应**：
// 引擎只认这些 source，其它字符串会被配置校验拒绝——否则规则会被静默装配却
// 永不触发（拼错 `disk_watermak` / 写不存在的 `cpu_high` 都是这个形态）。
//
// 新增 source 的顺序：先在此加常量 + 加入 AlertSources()，再在引擎加分派点。
const (
	// SourceDiskWatermark 是磁盘水位轮询（阈值 = 使用百分比）。
	SourceDiskWatermark = "disk_watermark"
	// SourceQuotaWatermark 是 per-owner 配额水位轮询（阈值 = 使用百分比）。
	SourceQuotaWatermark = "quota_watermark"
	// SourceVolumeDegraded 是外部卷探针失败（事件驱动，恢复自动发恢复通知）。
	SourceVolumeDegraded = "volume_degraded"
	// SourceSyncFailed 是 syncmgr 任务进入 StatusFailed（事件驱动）。
	SourceSyncFailed = "sync_failed"
	// SourceLoginLocked 是认证失败锁定（暴力破解疑似，事件驱动）。
	SourceLoginLocked = "login_locked"
	// SourceNATFailure 是 NAT/中继拨号失败（事件驱动，同 peer 去抖 + 恢复通知）。
	SourceNATFailure = "nat_failure"
	// SourceChecksumMismatch 是全仓 checksum 巡检发现不一致（事件驱动）。
	SourceChecksumMismatch = "checksum_mismatch"
	// SourceSLOErrorBudget 是 SLO 错误预算燃烧过快（轮询驱动；见 SLOAlertThresholds）。
	//
	// 与前六个 source 的**语义差异**（配置侧必须知道）：这条规则的 `threshold` **不是**
	// 百分比或水位，而是 **burn rate 倍数**（1.0 = 正好按预算速度燃烧）。所以它的校验与
	// 其它 source 不同：`threshold` 必须 >= 1（0/负数无意义），且**必须同时配
	// `slo.objectives`**（没有 SLO 就没有预算可烧）。
	SourceSLOErrorBudget = "slo_error_budget"
)

// AlertSources 返回引擎支持的全部告警 source（配置校验的白名单来源）。
func AlertSources() []string {
	return []string{
		SourceDiskWatermark,
		SourceQuotaWatermark,
		SourceVolumeDegraded,
		SourceSyncFailed,
		SourceLoginLocked,
		SourceNATFailure,
		SourceChecksumMismatch,
		SourceSLOErrorBudget,
	}
}

// IsValidAlertSource 报告 source 是否是引擎已实现的告警源。
func IsValidAlertSource(source string) bool {
	return slices.Contains(AlertSources(), source)
}

// AlertRule 是告警规则（source 匹配 + threshold + channels）。
//
// Threshold 的**语义随 source 变**（这一直是设计上的张力，这里显式写清）：
//   - disk_watermark / quota_watermark：使用百分比（0-100）；
//   - slo_error_budget：**burn rate 倍数**（>=1；1.0 = 按预算速度，14.4 = 极快燃烧）；
//   - 其它事件型 source（volume_degraded / sync_failed / ...）：不使用 threshold。
type AlertRule struct {
	Source    string   `yaml:"source" mapstructure:"source"`       // 取值见 AlertSources()
	Threshold int      `yaml:"threshold" mapstructure:"threshold"` // 含义随 source 变，见类型注释
	Channels  []string `yaml:"channels" mapstructure:"channels"`
}

// AlertConfig 是告警引擎配置（Config 引用）。
type AlertConfig struct {
	Enabled bool        `yaml:"enabled" mapstructure:"enabled"`
	Rules   []AlertRule `yaml:"rules" mapstructure:"rules"`
	// PollInterval 是磁盘水位轮询间隔（默认 60s；0 = 关闭轮询只走事件驱动）。
	PollInterval time.Duration `yaml:"poll_interval" mapstructure:"poll_interval"`
}
