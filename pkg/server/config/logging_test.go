// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestValidateLogging 锁定 `logging` 段的 fail-closed 校验（枚举 + 轮转参数关系）。
func TestValidateLogging(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		lc      LoggingConfig
		wantSub string // 期望错误里的关键片段（"" = 期望通过）
	}{
		{"全零值通过（仅 stdout）", LoggingConfig{}, ""},
		{"合法完整", LoggingConfig{Level: "debug", Format: "json", File: "/tmp/x.log", MaxSize: 1 << 20, MaxArchives: 3}, ""},
		{"只配文件不轮转", LoggingConfig{File: "/var/log/sproxy.log"}, ""},
		{"非法级别", LoggingConfig{Level: "verbose"}, "logging.level"},
		{"非法格式", LoggingConfig{Format: "xml"}, "logging.format"},
		{"负 max_size", LoggingConfig{MaxSize: -1}, "logging.max_size"},
		{"负 max_archives", LoggingConfig{MaxArchives: -1}, "logging.max_archives"},
		{"轮转无归档上限", LoggingConfig{MaxSize: 1 << 20, MaxArchives: 0}, "logging.max_archives"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateLogging(tc.lc)
			if tc.wantSub == "" {
				if err != nil {
					t.Fatalf("期望通过，得到错误: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("期望 %q 相关错误，实际通过", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("错误 %q 未包含 %q", err.Error(), tc.wantSub)
			}
		})
	}
}

// TestConfigValidate_RejectsBadLogging 锁定「配置文件里的坏 logging 段会拒绝启动」，
// 而不只是消费侧（initLogger）才报错。
func TestConfigValidate_RejectsBadLogging(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Logging.Level = "trace"
	if err := cfg.Validate(); err == nil {
		t.Fatal("Config.Validate 应拒绝非法 logging.level")
	}
	cfg = Default()
	cfg.Logging.MaxSize = 1024
	cfg.Logging.MaxArchives = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("Config.Validate 应拒绝 max_size>0 但 max_archives=0")
	}
}

// TestDefaultLoggingIsZero 锁定默认值纪律（AGENTS.md 7c）：logging 段默认全零值，
// 语义为「仅 stdout、info、text、不轮转」——默认行为与旧版等价，且不产生任何文件。
func TestDefaultLoggingIsZero(t *testing.T) {
	t.Parallel()
	lc := Default().Logging
	if lc != (LoggingConfig{}) {
		t.Fatalf("Default().Logging 应为全零值（安全默认），got %+v", lc)
	}
}

// TestConfigExampleYAMLLoads 锁定「仓库自带的 config.example.yaml 必须能被真实加载+校验」。
// 背景：logging 段的 `max_size: ""` 曾让示例文件解析失败（ByteSize 不接受空串），
// 而示例是可复制粘贴的事实源——它坏了等于给所有新部署埋坑（用户实测才发现）。
func TestConfigExampleYAMLLoads(t *testing.T) {
	t.Parallel()
	cfg, err := LoadConfig(filepath.Join("..", "..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatalf("config.example.yaml 加载/校验失败: %v", err)
	}
	if cfg.Logging.Level != "info" || cfg.Logging.Format != "text" {
		t.Fatalf("示例 logging 段解码异常: %+v", cfg.Logging)
	}
	if cfg.Logging.File != "" || cfg.Logging.MaxSize != 0 {
		t.Fatalf("示例应保持「仅 stdout / 不轮转」默认: %+v", cfg.Logging)
	}
}
