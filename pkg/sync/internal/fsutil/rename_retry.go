// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fsutil

import (
	"fmt"
	"time"
)

// rename_retry.go 提供**有界重试的原子替换**（tmp + rename 落盘的收尾一步）。
//
// 动机（2026-12-04，CI `Test Heavy (windows, race)` 实测）：`os.Rename` 覆盖一个**正被其它
// 句柄占用**的目标（同进程读侧刚打开、杀软/索引器扫描、CI 上并发用例）在 Windows 上会失败
// （sharing violation / Access is denied），而在 POSIX 上恒成功 ⇒ 表现为「偶发落盘失败」：
//
//	secretdata: 分块上传失败: … rename …\.<blob>.tmp-254375776 → <blob>: Access is denied
//
// 这不是逻辑错误而是**平台语义差异**，有界退避重试是标准处置（给占用者释放句柄的时间）。
//
// **不弱化正确性**：重试耗尽仍返回错误（调用方照旧上抛）——重试只把「瞬时竞争」与「真实故障」
// 区分开，绝不静默吞掉落盘失败。
//
// 同一 remedy 在 `pkg/tunnel/hub/rename_retry.go` 另有一份（该层不能 import 本 internal 包）。
const (
	renameRetryAttempts = 5
	renameRetryBackoff  = 20 * time.Millisecond
)

// RenameWithRetry 调用 rename(tmp, dst)，失败时做有界退避重试；全部失败返回最后一次错误。
// rename 以参数注入：单测可注入「前 N 次失败」确定性验证重试路径（Windows sharing violation
// 无法在 POSIX 上复现，也不宜用全局可变态注入）。
func RenameWithRetry(rename func(string, string) error, tmp, dst string) error {
	var err error
	for i := range renameRetryAttempts {
		if err = rename(tmp, dst); err == nil {
			return nil
		}
		if i < renameRetryAttempts-1 {
			time.Sleep(renameRetryBackoff)
		}
	}
	return fmt.Errorf("原子替换 %s 失败（%d 次尝试后）: %w", dst, renameRetryAttempts, err)
}
