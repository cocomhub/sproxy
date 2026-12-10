// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// WriteFile 在 root 下写 `rel`（**自动建父目录**，`rel` 用 `/` 分隔、自动转平台分隔符）。
//
// 为什么收敛（2026-12-09）：这个 8 行构造在 5 个包里各写一份（`pkg/sync` 的
// `writeTestFile`、`pkg/volume/ext/s3` / `pkg/volume/webdav` / `cmd/sproxy` 的
// `e2eWriteLocal`），扫描相似度 **1.00**。它同时承载两条隐含约定：
//   - 测试数据必须用 `filepath.FromSlash` 转换（否则 Windows 上 `/` 被当普通字符）；
//   - 权限固定 0o644 / 目录 0o755（用例不关心权限，关心内容的可读性）。
func WriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("建父目录 %s: %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("写文件 %s: %v", full, err)
	}
}

// ReadFile 读 root 下的 `rel`（`rel` 用 `/` 分隔），失败即 `t.Fatal`。
//
// 与 `WriteFile` 成对：测试里「写进去 → 读回来比对」是最常见的形态，两端的路径转换
// 必须同源（`filepath.FromSlash`），否则 Windows 上会出现「写成功但读不到」。
func ReadFile(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("读取本地文件 %s 失败: %v", rel, err)
	}
	return string(data)
}
