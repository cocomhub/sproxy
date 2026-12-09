// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package atomicfile 承载**原子落盘**的唯一实现：同目录临时文件 → 写入 → fsync → 关闭 →
// 有界重试的 rename 覆盖目标。
//
// 为什么需要（2026-12-05 收敛）：本仓有 12+ 处手写同样的 tmp→rename 流程，另有**三份**
// 逐字相同的「rename 有界重试」（`pkg/storage.Root.AtomicRename`、`pkg/sync/internal/fsutil`、
// `pkg/tunnel/hub`）。这类代码的失效方式很隐蔽：
//   - 漏 `Sync` ⇒ 断电后目标可能是**长度正确但内容为空洞**的文件（比"写了一半"更难查）；
//   - 漏 `defer Remove(tmp)` ⇒ 失败路径在数据目录里堆 `.tmp` 垃圾；
//   - 先删目标再 rename ⇒ 任何失败都会造成「新旧两不存」（静默数据丢失）。
//
// 定位：零第三方依赖（仅标准库）⇒ 主仓与各子 module 共用。
package atomicfile

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// 重试参数（2026-12-04 CI `Test Heavy (windows, race)` 实测：Windows 上目标被同进程读句柄/
// 杀软/索引器短暂占用时 rename 会报 sharing violation，20ms 固定退避 5 次足以覆盖）。
const (
	renameAttempts = 5
	renameBackoff  = 20 * time.Millisecond

	// DefaultPerm 是 `perm == 0` 时的落盘权限（不含敏感内容也按 0600 处理，统一策略）。
	DefaultPerm fs.FileMode = 0o600
)

// RenameWithRetry 调用 rename(tmp, dst)，失败时做有界退避重试；全部失败返回最后一次错误。
//
// rename 以参数注入：单测可注入「前 N 次失败」确定性验证重试路径（Windows sharing
// violation 无法在 POSIX 上复现，也不宜用全局可变态注入）。
//
// **不弱化正确性**：重试耗尽仍返回错误（调用方照旧上抛）—— 重试只是把「瞬时占用」与
// 「真失败」区分开，绝不静默吞掉落盘失败。**绝不删除目标**：失败时目标保持原样。
func RenameWithRetry(rename func(tmp, dst string) error, tmp, dst string) error {
	var err error
	for i := range renameAttempts {
		if err = rename(tmp, dst); err == nil {
			return nil
		}
		if i < renameAttempts-1 {
			time.Sleep(renameBackoff)
		}
	}
	return fmt.Errorf("原子替换 %s 失败（%d 次尝试后）: %w", dst, renameAttempts, err)
}

// Write 原子写入 `path`：在**同目录**建临时文件，交由 write 写内容，随后 fsync + close +
// `RenameWithRetry` 覆盖目标。
//
// 约束：
//   - 临时文件必须与目标同目录（跨设备 rename 不是原子操作）；
//   - `perm` 为 0 时用 DefaultPerm；Windows 上 Chmod 只能切换只读位，权限不精确（平台语义）；
//   - 任何一步失败 ⇒ 返回错误且**清理临时文件**，目标保持原样（不出现半写文件）。
//
// 调用方负责父目录存在（各处的 MkdirAll 语义与权限不同，统一做主目录创建反而会掩盖差异）。
func Write(path string, perm fs.FileMode, write func(io.Writer) error) error {
	return writeWithCommit(filepath.Dir(path), path, perm, write, func(tmp string) error {
		return RenameWithRetry(os.Rename, tmp, path)
	})
}

// WriteWithCommit 与 Write 相同，但把「临时文件已 fsync/close 之后」的提交动作交给
// commit（参数是临时文件路径）。调用方可在 commit 内做**最终身份校验**并原子 rename，
// 从而把「写文件」与「提交目标」分离：校验与 rename 之间不会插入新的覆盖者。
// commit 返回错误时临时文件仍会被清理，目标保持原样。
func WriteWithCommit(path string, perm fs.FileMode, write func(io.Writer) error, commit func(tmp string) error) error {
	return WriteWithCommitIn(filepath.Dir(path), path, perm, write, commit)
}

// WriteWithCommitIn 与 WriteWithCommit 相同，但临时文件放在 tmpDir（必须与目标同一文件系统，
// 保证 rename 原子）。用于「目标目录可能被并发删除」的场景：把临时文件放在生命周期更长、
// 清理方不会扫描的目录，避免删除方撞上打开中的临时文件（Windows sharing violation）。
// 调用方负责 tmpDir 存在。
func WriteWithCommitIn(tmpDir, path string, perm fs.FileMode, write func(io.Writer) error, commit func(tmp string) error) error {
	return writeWithCommit(tmpDir, path, perm, write, commit)
}

// writeWith 是 Write 的可注入 rename 版本（仅包内测试用：确定性模拟「rename 持续失败」
// ——Windows 句柄占用无法在 POSIX 复现，也不宜用全局可变态注入）。
func writeWith(path string, perm fs.FileMode, write func(io.Writer) error, rename func(tmp, dst string) error) error {
	return writeWithCommit(filepath.Dir(path), path, perm, write, func(tmp string) error {
		return RenameWithRetry(rename, tmp, path)
	})
}

func writeWithCommit(tmpDir, path string, perm fs.FileMode, write func(io.Writer) error, commit func(tmp string) error) error {
	tmp, err := os.CreateTemp(tmpDir, "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return fmt.Errorf("原子写入 %s: 创建临时文件: %w", path, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // rename 成功后为 no-op；失败路径清理残留

	if err := applyPerm(tmp, perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("原子写入 %s: 设置权限: %w", path, err)
	}
	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("原子写入 %s: 写临时文件: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("原子写入 %s: fsync: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("原子写入 %s: 关闭临时文件: %w", path, err)
	}
	if err := commit(tmpName); err != nil {
		return fmt.Errorf("原子写入 %s: %w", path, err)
	}
	return nil
}

// WriteFile 是 Write 的整块字节版本（最小权限 0600 之外的权限由 perm 指定）。
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	return Write(path, perm, func(w io.Writer) error {
		_, werr := w.Write(data)
		return werr
	})
}

// applyPerm 收紧临时文件权限（CreateTemp 默认 0600；需要更宽时由 perm 显式给出）。
func applyPerm(f *os.File, perm fs.FileMode) error {
	if perm == 0 {
		perm = DefaultPerm
	}
	return f.Chmod(perm)
}
