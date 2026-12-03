// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// log_read_failure.go 是「读取用户文件失败」日志级的**唯一实现**。
//
// 判据（2026-12-04 真实数据驱动）：WSL 部署实例 3 天日志里 `打开文件失败 error="… 范围读取被取消 …"`
// 共 **65 条 ERROR**——全部是客户端主动中断（浏览器 seek/暂停、播放器取消 Range、网关断连）。
// 这类错误：
//   - 污染 ERROR 率与告警（运维无法区分「真读失败」与「用户点了暂停」）；
//   - 与同名真实故障混在一起，掩盖真问题。
//
// 因此统一约定：
//   - `context.Canceled` / `context.DeadlineExceeded`（客户端放弃）⇒ **Debug**，文案改为「读取被取消」
//     （仍可见，便于排查「为什么这个文件没下载成功」）；
//   - 其余 ⇒ **Error**，文案保持「打开文件失败」（不降低可观测性）。

import (
	"context"
	"errors"
	"log/slog"
)

// logReadFailure 按成因选择日志级别（客户端放弃 vs 真实失败）。
//
// volume 为空时省略该字段（保持既有日志形态，避免无意义空键）。
func logReadFailure(logger *slog.Logger, filename, volume string, err error) {
	if logger == nil {
		return
	}
	args := []any{"file_name", filename}
	if volume != "" {
		args = append(args, "volume", volume)
	}
	args = append(args, "error", errStringOrNil(err))

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		logger.Debug("读取被取消（客户端放弃/断连，非数据故障）", args...)
		return
	}
	logger.Error("打开文件失败", args...)
}

// errStringOrNil 防止 nil error 被格式化成 "<nil>"（会误导排查）。
func errStringOrNil(err error) string {
	if err == nil {
		return "unknown"
	}
	return err.Error()
}
