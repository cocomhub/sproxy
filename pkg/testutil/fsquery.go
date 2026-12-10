// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// WriteFiles 把 `files`（rel → 内容）逐个写到 root 下（`rel` 用 `/` 分隔）。
//
// 为什么收敛（2026-12-09）：`pkg/migrate` 的 `seedSrc` 与 `cmd/sclient` 的
// `migrateSeedFiles` 是**逐字相同**的「map → 写文件树」循环（相似度 0.97）。
func WriteFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		WriteFile(t, root, rel, content)
	}
}

// FindFilesContaining 递归扫描 dir，返回**内容包含 needle** 的文件路径（顺序不定）。
//
// 用途：断言「落盘内容不是明文」这类 at-rest 加密用例。
//
// 为什么收敛（2026-12-09）：`pkg/cloud` 的 `scanPlaintext` 与 `pkg/server` 的
// `scanLedgerPlaintext` 是**逐字相同**的实现（相似度 0.97）。语义上有两条隐含约定：
//   - 遍历/读取失败**跳过**（这是「找证据」的辅助断言，不是完整性校验）；
//   - 目录不计入（只查文件内容）。
func FindFilesContaining(t *testing.T, dir, needle string) []string {
	t.Helper()
	var hits []string
	//nolint:gosec // G122：测试辅助「找证据」，遍历期间目录不被并发改写（调用方持有 t.TempDir）
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error { // 遍历失败 ⇒ 视为「无命中」（找证据用，非完整性校验）
		if err != nil || d.IsDir() {
			return nil //nolint:nilerr // 找证据用：遍历/读失败不算命中
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		if bytes.Contains(b, []byte(needle)) {
			hits = append(hits, p)
		}
		return nil
	})
	return hits
}
