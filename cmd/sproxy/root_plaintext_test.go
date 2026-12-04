// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server"
)

// TestReportPlaintextExposure 锁定启动期接线：明文配置必须真的打进日志
// （判据本身在 config.PlaintextExposures 单测；这里防止「忘了调用」的接线缺陷）。
func TestReportPlaintextExposure(t *testing.T) {
	t.Parallel()

	t.Run("明文配置产生告警", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))

		cfg := server.Default()
		cfg.Addr = ":18083"
		cfg.TLS.Enabled = false
		reportPlaintextExposure(logger, cfg)

		if !strings.Contains(buf.String(), "明文暴露") {
			t.Fatalf("应输出明文暴露告警，got %q", buf.String())
		}
		if !strings.Contains(buf.String(), "POST /tunnel") {
			t.Fatalf("告警应包含具体暴露面，got %q", buf.String())
		}
	})

	t.Run("安全配置无输出", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))
		reportPlaintextExposure(logger, server.Default())
		if buf.Len() != 0 {
			t.Fatalf("默认（TLS 开启）不应有告警，got %q", buf.String())
		}
	})

	t.Run("nil 安全", func(t *testing.T) {
		t.Parallel()
		reportPlaintextExposure(nil, server.Default())
		reportPlaintextExposure(slog.Default(), nil)
	})
}
