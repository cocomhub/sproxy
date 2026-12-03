// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// log_read_failure_test.go 锁定「客户端中断不得记 ERROR」（2026-12-04）。
//
// 真实数据（WSL 部署实例 3 天日志）：`打开文件失败 error="secretdata: 范围读取被取消 …"`
// 共 **65 条 ERROR**——全部是客户端主动中断（浏览器 seek/暂停、播放器取消 Range 请求）。
// 这是正常生命周期，却：
//   - 污染 ERROR 率与告警（运维无法区分「真读失败」与「用户点了暂停」）；
//   - 掩盖同名的真实故障。
// ⇒ 统一到一个日志助手：`context.Canceled`/`DeadlineExceeded`（客户端放弃）降为 Debug，
// 其余仍 Error（不降低可观测性）。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// newCaptureLogger 返回把日志写入 buf 的 logger（Debug 级别，便于断言「不写 ERROR」）。
func newCaptureLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// TestLogReadFailure_ClientCancelIsNotError 客户端取消 ⇒ 不得写 ERROR。
func TestLogReadFailure_ClientCancelIsNotError(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logReadFailure(newCaptureLogger(&buf), "a.bin", "", fmt.Errorf("范围读取被取消: %w", context.Canceled))

	out := buf.String()
	if strings.Contains(out, "level=ERROR") {
		t.Fatalf("客户端取消不得记 ERROR（会污染错误率）：\n%s", out)
	}
	if !strings.Contains(out, "取消") {
		t.Fatalf("取消仍应可见（Debug），否则无法排查：\n%s", out)
	}
}

// TestLogReadFailure_RealErrorStaysError 真实读取失败仍必须是 ERROR（不得降噪过度）。
func TestLogReadFailure_RealErrorStaysError(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logReadFailure(newCaptureLogger(&buf), "a.bin", "", errors.New("解密失败: message authentication failed"))

	out := buf.String()
	if !strings.Contains(out, "level=ERROR") {
		t.Fatalf("真实读取失败必须记 ERROR（不可静默）：\n%s", out)
	}
	if !strings.Contains(out, "打开文件失败") {
		t.Fatalf("日志文案应保持既有语义：\n%s", out)
	}
}

// TestLogReadFailure_DeadlineExceededIsNotError 超时（同样是客户端/网关放弃）不得记 ERROR。
func TestLogReadFailure_DeadlineExceededIsNotError(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logReadFailure(newCaptureLogger(&buf), "b.bin", "vol1", fmt.Errorf("读取: %w", context.DeadlineExceeded))
	if strings.Contains(buf.String(), "level=ERROR") {
		t.Fatalf("DeadlineExceeded 属放弃（非损坏），不得记 ERROR：\n%s", buf.String())
	}
}
