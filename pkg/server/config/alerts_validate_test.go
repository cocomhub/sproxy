// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import "testing"

// TestAIAdvisor_ConfigValidate api_key_ref 空 + enabled=true → Validate 允许（运行期降级）。
func TestAIAdvisor_ConfigValidate(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Notify.Enabled = true
	cfg.Notify.AIAdvisor.Enabled = true
	cfg.Notify.AIAdvisor.APIKeyRef = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("api_key_ref 空 + enabled=true 应允许（运行期降级），got %v", err)
	}
	// 非法环境变量名拒绝（防脚枪）。
	cfg.Notify.AIAdvisor.APIKeyRef = "SPROXY AI KEY"
	if err := cfg.Validate(); err == nil {
		t.Fatal("含空格的 api_key_ref 应拒绝")
	}
	cfg.Notify.AIAdvisor.APIKeyRef = "SPROXY_OPENAI_API_KEY"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("合法 api_key_ref 应允许: %v", err)
	}
}

// TestAlerts_SourceValidated alerts.rules[].source 必须是已实现的 source 之一。
//
// 背景（2026-12 实测）：`Engine` 只有 6 个 source 的分派点（disk_watermark /
// quota_watermark / volume_degraded / sync_failed / login_locked / nat_failure /
// checksum_mismatch），但配置侧**没有任何校验** ⇒ 拼错（`disk_watermak`）或写一个
// 不存在的 source（`cpu_high`）时，引擎会**静默地永不触发**：规则被装配、Start 被调用、
// 轮询照跑，就是匹配不上任何事件。配置改了但什么都没发生——正是 B4 那类缺陷。
func TestAlerts_SourceValidated(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		source  string
		wantErr bool
	}{
		{name: "disk_watermark", source: "disk_watermark"},
		{name: "quota_watermark", source: "quota_watermark"},
		{name: "volume_degraded", source: "volume_degraded"},
		{name: "sync_failed", source: "sync_failed"},
		{name: "login_locked", source: "login_locked"},
		{name: "nat_failure", source: "nat_failure"},
		{name: "checksum_mismatch", source: "checksum_mismatch"},
		{name: "拼写错误", source: "disk_watermak", wantErr: true},
		{name: "不存在的 source", source: "cpu_high", wantErr: true},
		{name: "空 source", source: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			cfg.Alerts.Enabled = true
			cfg.Alerts.Rules = []AlertRule{{Source: tc.source, Threshold: 80, Channels: []string{"wecom"}}}
			err := cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("source=%q 应被拒绝（引擎没有该 source 的分派点 ⇒ 静默永不触发）", tc.source)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("source=%q 应允许，got %v", tc.source, err)
			}
		})
	}
}

// TestAlerts_RuleRequiresChannel alerts.rules[].channels 为空时规则永不投递。
func TestAlerts_RuleRequiresChannel(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Alerts.Enabled = true
	cfg.Alerts.Rules = []AlertRule{{Source: "disk_watermark", Threshold: 80}} // 无 channels
	if err := cfg.Validate(); err == nil {
		t.Fatal("channels 为空的规则应被拒绝（fire 时 channelsFor 返回空 ⇒ 通知永不投递，配置静默失效）")
	}
	cfg.Alerts.Rules[0].Channels = []string{"wecom"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("有 channels 的规则应允许: %v", err)
	}
}

// TestAlerts_SLOErrorBudgetRuleValidation slo_error_budget 规则的两条特有约束：
// threshold 是 burn rate 倍数（>=1）、必须同时配 slo.objectives。
//
// 为什么必须校验：threshold=0 会让 `burnRate >= 0` 恒真 ⇒ 永不停歇的告警；没有
// slo.objectives 时引擎拿不到快照 ⇒ 规则静默永不触发（B9 那类「配了不生效」缺陷）。
func TestAlerts_SLOErrorBudgetRuleValidation(t *testing.T) {
	t.Parallel()
	withSLO := func(cfg *Config) *Config {
		cfg.SLO.Objectives = []SLOObjective{{Name: "http", Objective: 0.999}}
		return cfg
	}
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr bool
	}{
		{
			name: "合法：threshold=1 + 有 SLO",
			mutate: func(c *Config) {
				withSLO(c)
				c.Alerts.Rules = []AlertRule{{Source: SourceSLOErrorBudget, Threshold: 1, Channels: []string{"wecom"}}}
			},
		},
		{
			name: "合法：多阈值",
			mutate: func(c *Config) {
				withSLO(c)
				c.Alerts.Rules = []AlertRule{
					{Source: SourceSLOErrorBudget, Threshold: 5, Channels: []string{"wecom"}},
					{Source: SourceSLOErrorBudget, Threshold: 14, Channels: []string{"wecom"}},
				}
			},
		},
		{
			name: "threshold=0 拒绝（会让 burnRate>=0 恒真）",
			mutate: func(c *Config) {
				withSLO(c)
				c.Alerts.Rules = []AlertRule{{Source: SourceSLOErrorBudget, Threshold: 0, Channels: []string{"wecom"}}}
			},
			wantErr: true,
		},
		{
			name: "threshold 负数拒绝",
			mutate: func(c *Config) {
				withSLO(c)
				c.Alerts.Rules = []AlertRule{{Source: SourceSLOErrorBudget, Threshold: -3, Channels: []string{"wecom"}}}
			},
			wantErr: true,
		},
		{
			name: "无 slo.objectives 拒绝（没有预算可烧）",
			mutate: func(c *Config) {
				c.Alerts.Rules = []AlertRule{{Source: SourceSLOErrorBudget, Threshold: 5, Channels: []string{"wecom"}}}
			},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			cfg.Alerts.Enabled = true
			tc.mutate(cfg)
			err := cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("应被拒绝（配置错误必须 fail-closed）")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("应允许，got %v", err)
			}
		})
	}
}
