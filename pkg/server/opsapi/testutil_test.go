// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package opsapi

import (
	"io"
	"log/slog"
)

// testLogger 返回输出到 io.Discard 的日志器（本包下放后自带一份：测试不得反向依赖
// pkg/server 的 server_test_common_test.go，R6）。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
