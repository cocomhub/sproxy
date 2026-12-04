// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

// TestPlaintextExposures 锁定「非回环明文暴露」的启动告警判据：
//   - TLS 关闭 + 非回环主监听 ⇒ 告警；
//   - hub WS 挂在明文主监听 ⇒ 追加告警；
//   - hub raw TCP / xfer_tcp 明文 + 非回环监听 ⇒ 告警；
//   - 全部 loopback 或已启用 TLS ⇒ 无告警（零回归，不误伤反代终止 TLS 的部署）。
func TestPlaintextExposures(t *testing.T) {
	t.Parallel()

	t.Run("默认配置（TLS 开启）无告警", func(t *testing.T) {
		t.Parallel()
		if got := Default().PlaintextExposures(); len(got) != 0 {
			t.Fatalf("默认配置不应告警，got %v", got)
		}
	})

	t.Run("TLS 关闭但仅监听回环无告警", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Addr = "127.0.0.1:18083"
		cfg.TLS.Enabled = false
		if got := cfg.PlaintextExposures(); len(got) != 0 {
			t.Fatalf("回环监听不应告警，got %v", got)
		}
	})

	t.Run("TLS 关闭 + 全接口监听告警", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Addr = ":18083"
		cfg.TLS.Enabled = false
		got := cfg.PlaintextExposures()
		if len(got) != 1 || !strings.Contains(got[0], "POST /tunnel") {
			t.Fatalf("应产生主监听明文告警，got %v", got)
		}
	})

	t.Run("hub WS 挂在明文主监听追加告警", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Addr = "0.0.0.0:18083"
		cfg.TLS.Enabled = false
		cfg.Hub.Enabled = true
		cfg.Hub.Transports.WS.Enabled = true
		if got := cfg.PlaintextExposures(); len(got) != 2 {
			t.Fatalf("应产生主监听 + hub WS 两条告警，got %v", got)
		}
	})

	t.Run("hub raw TCP 非回环明文告警", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Hub.Enabled = true
		cfg.Hub.Transports.TCP.Enabled = true
		cfg.Hub.Transports.TCP.Listen = ":18090"
		got := cfg.PlaintextExposures()
		if len(got) != 1 || !strings.Contains(got[0], "raw TCP") {
			t.Fatalf("应产生 hub raw TCP 明文告警，got %v", got)
		}
	})

	t.Run("xfer_tcp 非回环明文告警 / 启用 TLS 后消失", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.Hub.Transports.XferTCP.Enabled = true
		cfg.Hub.Transports.XferTCP.Listen = ":18086"
		cfg.Hub.Transports.XferTCP.TLSEnabled = false
		if got := cfg.PlaintextExposures(); len(got) != 1 || !strings.Contains(got[0], "xfer_tcp") {
			t.Fatalf("应产生 xfer_tcp 明文告警，got %v", got)
		}
		cfg.Hub.Transports.XferTCP.TLSEnabled = true
		if got := cfg.PlaintextExposures(); len(got) != 0 {
			t.Fatalf("启用 TLS 后不应告警，got %v", got)
		}
	})
}
