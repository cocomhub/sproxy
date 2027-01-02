// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

// plaintext_and_path_helpers_gaps_test.go 补齐 config 包剩余低覆盖纯函数：
//   - PlaintextExposures 矩阵（主监听 TLS/回环/非回环/invalid、hub WS、hub raw TCP 默认与显式监听、
//     xfer_tcp 开关/TLS/回环/非回环）与 listenIsLoopback；
//   - effectiveWatermark / effectiveMaxEntryBytes（池级 max_bytes / 固定盘之和 / 动态盘忽略）；
//   - joinSlashPath / cleanSlashPath / isWindowsAbsPathForOS 边界；
//   - expandPathString：$$ 字面 $、非占位 $ 保留、嵌套展开、环、深度超限、未定义/非法名/未闭合。

import (
	"strings"
	"testing"
)

func TestPlaintextExposures_Matrix(t *testing.T) {
	t.Parallel()
	var nilCfg *Config
	if nilCfg.PlaintextExposures() != nil {
		t.Fatal("nil Config 应 nil")
	}

	base := func() *Config {
		c := Default()
		c.TLS.Enabled = false
		c.Addr = ":18083"
		return c
	}
	// 非回环 + TLS 关闭 ⇒ 主监听告警。
	if got := base().PlaintextExposures(); len(got) != 1 || !strings.Contains(got[0], "主 HTTP 监听") {
		t.Fatalf("非回环明文主监听应告警: %v", got)
	}
	// hub WS 挂在明文主监听 ⇒ 追加一条。
	c := base()
	c.Hub.Enabled = true
	c.Hub.Transports.WS.Enabled = true
	if got := c.PlaintextExposures(); len(got) != 2 || !strings.Contains(got[1], "hub WS 传输") {
		t.Fatalf("hub WS 应追加告警: %v", got)
	}
	// 回环 / TLS 开启 ⇒ 无主监听告警。
	for _, addr := range []string{"127.0.0.1:18083", "localhost:18083", "[::1]:18083"} {
		c = base()
		c.Addr = addr
		if got := c.PlaintextExposures(); len(got) != 0 {
			t.Fatalf("回环 %s 不应告警: %v", addr, got)
		}
	}
	c = base()
	c.TLS.Enabled = true
	if got := c.PlaintextExposures(); len(got) != 0 {
		t.Fatalf("TLS 开启不应告警: %v", got)
	}
	// 无法解析 host:port 的地址按非回环保守告警。
	c = base()
	c.Addr = "badhost"
	if got := c.PlaintextExposures(); len(got) != 1 {
		t.Fatalf("非法监听地址应保守告警: %v", got)
	}

	// hub raw TCP：默认监听为回环（不告警）；显式非回环告警；未启用/未开 TCP 不告警。
	c = base()
	c.TLS.Enabled = true
	c.Hub.Enabled = true
	c.Hub.Transports.TCP.Enabled = true
	if got := c.PlaintextExposures(); len(got) != 0 {
		t.Fatalf("hub TCP 默认回环不应告警: %v", got)
	}
	c.Hub.Transports.TCP.Listen = ":18084"
	if got := c.PlaintextExposures(); len(got) != 1 || !strings.Contains(got[0], "hub raw TCP 中继监听") {
		t.Fatalf("hub TCP 非回环应告警: %v", got)
	}
	c.Hub.Transports.TCP.Enabled = false
	if got := c.PlaintextExposures(); len(got) != 0 {
		t.Fatalf("hub TCP 未启用不应告警: %v", got)
	}

	// xfer_tcp：未启用/TLS/回环不告警；非回环 + tls_enabled=false 告警。
	c = base()
	c.TLS.Enabled = true
	c.Hub.Transports.XferTCP.Enabled = true
	c.Hub.Transports.XferTCP.TLSEnabled = false
	c.Hub.Transports.XferTCP.Listen = ":18086"
	if got := c.PlaintextExposures(); len(got) != 1 || !strings.Contains(got[0], "xfer_tcp 监听") {
		t.Fatalf("xfer_tcp 非回环明文应告警: %v", got)
	}
	c.Hub.Transports.XferTCP.TLSEnabled = true
	if got := c.PlaintextExposures(); len(got) != 0 {
		t.Fatalf("xfer_tcp 启用 TLS 不应告警: %v", got)
	}
	c.Hub.Transports.XferTCP.TLSEnabled = false
	c.Hub.Transports.XferTCP.Listen = "127.0.0.1:18086"
	if got := c.PlaintextExposures(); len(got) != 0 {
		t.Fatalf("xfer_tcp 回环不应告警: %v", got)
	}
	c.Hub.Transports.XferTCP.Listen = ""
	// 默认监听为回环（DefaultXferTCPListen）⇒ 不告警。
	if got := c.PlaintextExposures(); len(got) != 0 {
		t.Fatalf("xfer_tcp 默认监听不应告警: %v", got)
	}
}

func TestEffectiveCachePoolValues(t *testing.T) {
	t.Parallel()
	if got := (CachePoolConfig{}).effectiveWatermark(); got != defaultCacheWatermark {
		t.Fatalf("watermark=0 应默认 %v，got %v", defaultCacheWatermark, got)
	}
	if got := (CachePoolConfig{Watermark: 0.8}).effectiveWatermark(); got != 0.8 {
		t.Fatalf("显式 watermark 应透传，got %v", got)
	}
	if got := (CachePoolConfig{}).effectiveMaxEntryBytes(); got != 0 {
		t.Fatalf("池容量 0 时单条目上限应 0（不限），got %d", got)
	}
	if got := (CachePoolConfig{MaxEntryBytes: 1024}).effectiveMaxEntryBytes(); got != 1024 {
		t.Fatalf("显式 MaxEntryBytes 优先，got %d", got)
	}
	if got := (CachePoolConfig{MaxBytes: 4096}).effectiveMaxEntryBytes(); got != 1024 {
		t.Fatalf("池 max_bytes 1/4 应为 1024，got %d", got)
	}
	if got := (CachePoolConfig{Storages: []CacheStorageConfig{{MaxBytes: 2 << 10}, {MaxBytes: 6 << 10}, {MaxBytes: 0}}}).effectiveMaxEntryBytes(); got != (8<<10)/4 {
		t.Fatalf("固定盘之和 1/4 应为 %d，got %d", (8<<10)/4, got)
	}
}

func TestSlashPathHelpersAndWindowsAbs(t *testing.T) {
	t.Parallel()
	if got := cleanSlashPath("", false); got != "" {
		t.Fatalf("空串应空，got %q", got)
	}
	if got := cleanSlashPath("/a/../b", false); got != "/b" {
		t.Fatalf("POSIX clean 不符: %q", got)
	}
	if got := cleanSlashPath("C:", true); got != "C:/" {
		t.Fatalf("Windows 裸盘符应补斜杠: %q", got)
	}
	if got := cleanSlashPath("//server/share", true); got != "//server/share" {
		t.Fatalf("UNC 应保留双斜杠: %q", got)
	}
	if got := cleanSlashPath("//server/share/../x", true); got != "//server/x" {
		t.Fatalf("UNC clean 不符: %q", got)
	}

	if got := joinSlashPath("", "", true); got != "" {
		t.Fatalf("空 base+rel 应空，got %q", got)
	}
	if got := joinSlashPath("C:/base", "", true); got != "C:/base" {
		t.Fatalf("空 rel 应 clean base: %q", got)
	}
	if got := joinSlashPath("C:/base", "sub/../x", true); got != "C:/base/x" {
		t.Fatalf("Windows 相对拼接不符: %q", got)
	}
	if got := joinSlashPath("C:/base", "D:/abs", true); got != "D:/abs" {
		t.Fatalf("Windows 绝对 rel 应忽略 base: %q", got)
	}
	if got := joinSlashPath("/base", "/abs", false); got != "/abs" {
		t.Fatalf("POSIX 绝对 rel 应忽略 base: %q", got)
	}
	if got := joinSlashPath("", "rel", false); got != "rel" {
		t.Fatalf("空 base 应 clean rel: %q", got)
	}
	if got := joinSlashPath("/base/", "/rel", false); got != "/rel" {
		t.Fatalf("POSIX 绝对 rel 应忽略 base: %q", got)
	}
	if got := joinSlashPath("/base/", "rel", false); got != "/base/rel" {
		t.Fatalf("POSIX 拼接不符: %q", got)
	}

	for _, c := range []struct {
		p    string
		want bool
	}{
		{"C:/x", true},
		{`c:\x`, true},
		{`\x`, true},
		{"//server/share", true},
		{"/x", true},
		{"C:", false},
		{"rel/x", false},
	} {
		if got := isWindowsAbsPathForOS(c.p); got != c.want {
			t.Fatalf("isWindowsAbsPathForOS(%q)=%v want %v", c.p, got, c.want)
		}
	}
}

func TestExpandPathString_Edges(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		vars map[string]string
		want string
	}{
		{"plain", nil, "plain"},
		{"a$$b", nil, "a$b"},
		{"$FOO", nil, "$FOO"}, // 非 ${} 占位：保留字面 $
		{"$${FOO}", map[string]string{"FOO": "x"}, "${FOO}"},
		{"${A}/${B}", map[string]string{"A": "/root", "B": "sub"}, "/root/sub"},
		{"${A}", map[string]string{"A": "${B}", "B": "nested"}, "nested"},
		{"tail$", nil, "tail$"},
	}
	for _, c := range cases {
		got, err := expandPathString(c.raw, c.vars, map[string]bool{}, 0)
		if err != nil || got != c.want {
			t.Fatalf("expandPathString(%q)=%q err=%v want %q", c.raw, got, err, c.want)
		}
	}
	if _, err := expandPathString("${NOPE}", map[string]string{}, map[string]bool{}, 0); err == nil || !strings.Contains(err.Error(), "未定义的路径变量") {
		t.Fatalf("未定义变量应报错，got %v", err)
	}
	if _, err := expandPathString("${1BAD}", map[string]string{}, map[string]bool{}, 0); err == nil || !strings.Contains(err.Error(), "非法路径变量名") {
		t.Fatalf("非法变量名应报错，got %v", err)
	}
	if _, err := expandPathString("${UNCLOSED", map[string]string{}, map[string]bool{}, 0); err == nil || !strings.Contains(err.Error(), "未闭合") {
		t.Fatalf("未闭合应报错，got %v", err)
	}
	if _, err := expandPathString("${A}", map[string]string{"A": "${B}", "B": "${A}"}, map[string]bool{}, 0); err == nil || !strings.Contains(err.Error(), "循环引用") {
		t.Fatalf("循环引用应报错，got %v", err)
	}
	if _, err := expandPathString("${A}", map[string]string{"A": "x"}, map[string]bool{}, maxPathVarDepth+1); err == nil || !strings.Contains(err.Error(), "最大深度") {
		t.Fatalf("深度超限应报错，got %v", err)
	}
}
