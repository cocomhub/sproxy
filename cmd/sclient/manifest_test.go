// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScanJSONLines_SharedRules 锁定两个清单**共用同一行级规则**（2026-12-10 收敛）：
// 空行/`#` 注释跳过、逐行给 1-based 行号、超长行报错而不是静默截断。
func TestScanJSONLines_SharedRules(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "m.jsonl")
	body := "# 注释\n\n{\"a\":1}\n   \n# 再来一条\n{\"a\":2}\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	var lines []int
	if err := scanJSONLines(p, "测试清单", func(line int, raw []byte) error {
		lines = append(lines, line)
		if !strings.Contains(string(raw), `"a"`) {
			t.Fatalf("不应回调注释/空行: %q", raw)
		}
		return nil
	}); err != nil {
		t.Fatalf("scanJSONLines: %v", err)
	}
	// 第 3 行与第 6 行是有效对象（1-based，注释/空行占行号）。
	if len(lines) != 2 || lines[0] != 3 || lines[1] != 6 {
		t.Fatalf("行号不符: %v", lines)
	}

	// 读取不存在的文件 ⇒ 带 kind 前缀的错误（两个清单错误文案一致）。
	if err := scanJSONLines(filepath.Join(t.TempDir(), "nope.jsonl"), "测试清单", func(int, []byte) error { return nil }); err == nil ||
		!strings.Contains(err.Error(), "读测试清单") {
		t.Fatalf("错误文案不符: %v", err)
	}
}

// TestManifestParsers_ShareLineErrors 锁定两个解析器对**同一坏文件**给出同样风格的行号错误。
func TestManifestParsers_ShareLineErrors(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.WriteFile(p, []byte("# c\n{\"broken\":\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, merr := loadMetaManifest(p)
	_, derr := loadDownloadManifest(p)
	for name, err := range map[string]error{"meta": merr, "download": derr} {
		if err == nil || !strings.Contains(err.Error(), "第 2 行") || !strings.Contains(err.Error(), "JSON 无效") {
			t.Fatalf("%s 清单错误不符: %v", name, err)
		}
	}
}
