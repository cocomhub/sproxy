// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudfilename

// entries_fuzz_test.go 给 `ParseEntries` 加 fuzz（2026-12，设计 §4.8）。
//
// 为什么选它：它是**外部输入的第一道解析**（`scloud-download --file` 的条目文件、
// 以及将来任何「批量 URL 清单」入口），格式契约有 5 条边界（Tab 分隔、CRLF、注释行、
// 多 Tab 只取前两列、URL 含空格）。手工用例已覆盖这些点，但**没有机械化探索**——
// 而 CLI 会被喂任意文本（用户复制粘贴、Windows/Unix 混排、二进制误当文本）。
//
// 断言的是**不变量**（不是具体输出）：
//   - 绝不 panic（含非法 UTF-8、超长行、只有 Tab）；
//   - 返回条目的 URL 非空且已 trim（空行/注释行不产出条目）；
//   - 条目数 ≤ 非空非注释行数（不会凭空造条目）。

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzParseEntries(f *testing.F) {
	// 种子来自真实契约（见 ParseEntries 的文档注释）。
	seeds := []string{
		"http://example.com/a.mp4\n",
		"http://example.com/a.mp4\tnamed.mp4\n",
		"http://example.com/a b.mp4\tnamed with space.mp4\n",
		"# comment\nhttp://example.com/x\n\n",
		"http://example.com/a.mp4\r\nhttp://example.com/b.mp4\r\n",
		"http://example.com/a\tn1\tn2\tn3\n",
		"\t\t\n",
		"   \n",
		"http://example.com/" + strings.Repeat("x", 4096) + "\n",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, content string) {
		// 不变量 1：绝不 panic（fuzz 本身能捕获 panic，这里显式说明意图）。
		entries := ParseEntries(content)

		// 计算「应被考虑的行数」上界（非空、非注释）。
		lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		expectedMax := 0
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			expectedMax++
		}
		if len(entries) > expectedMax {
			t.Fatalf("条目数 %d > 非空非注释行数 %d（凭空造条目）", len(entries), expectedMax)
		}

		// 不变量 2：URL 非空且无首尾空白。
		for i, e := range entries {
			if e.URL == "" {
				t.Fatalf("条目 %d 的 URL 为空（空行/注释不应产出条目）", i)
			}
			if strings.TrimSpace(e.URL) != e.URL {
				t.Fatalf("条目 %d 的 URL 未 trim：%q", i, e.URL)
			}
			if !utf8.ValidString(e.URL) && utf8.ValidString(content) {
				t.Fatalf("合法 UTF-8 输入产出了非法 UTF-8 URL：%q", e.URL)
			}
		}

		// 不变量 3：含 NUL 的行不崩（Go string 允许 NUL，但调用方可能传给 syscall）。
		for _, e := range entries {
			if strings.ContainsRune(e.URL, 0) {
				// 允许存在（本函数不做清洗），但必须已被 TrimSpace 处理且不 panic。
				break
			}
		}
	})
}
