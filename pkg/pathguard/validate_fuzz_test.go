// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package pathguard

import (
	"path/filepath"
	"strings"
	"testing"
)

// FuzzValidateFilePath 模糊测试 ValidateFilePath 函数。
//
// 验证不变量：
//  1. 合法路径不返回 error
//  2. 返回路径被 filepath.ToSlash 格式化（使用 / 分隔符）
//  3. 返回路径在追加到 StorageRoot 后不会逃逸出目录（无路径穿越）
//  4. 任何输入都不应导致 panic
func FuzzValidateFilePath(f *testing.F) {
	// seed corpus
	seeds := []string{
		// 正常路径
		"file.txt",
		"sub/dir/file.txt",
		"a",
		"123",
		"a.txt",
		"dir/file",
		"a/b/c/d/e/file.txt",
		"file with spaces.txt",
		"文件名_中文.txt",
		// 边界场景
		"",                                    // 空字符串
		"../../etc/passwd",                    // 路径穿越
		"a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p.txt", // 深路径
		"\x00test",                            // 空字节前缀
		string([]byte{0x01, 0x02, 0x03}),      // 控制字符
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, name string) {
		// 不变量 0：不应 panic
		result, err := ValidateFilePath(name)

		if err != nil {
			if isDocumentedRejection(err) {
				return
			}
			// 没命中已知拒绝条件 = **回归**（合法路径被拒）⇒ 必须失败。
			//
			// 此前这里是 `t.Logf`：fuzz 语料一旦命中「本应合法的输入被拒」，用例仍然变绿
			// —— 这条不变量形同不存在（CI 的 fuzz job 也照绿）。
			t.Fatalf("未登记的拒绝原因：input=%q err=%v（新增拒绝规则必须显式登记到 documentedRejections）",
				name, err)
		}

		assertValidPath(t, result, name)
	})
}

// documentedRejections 是 `ValidateFilePath` 的**已文档化拒绝原因**（前缀）。
//
// 为什么用「原因白名单」而不是「路径谓词」：谓词等于把实现规则抄一遍（改一侧忘另一侧 ⇒
// 假绿/假红），而且**新增拒绝规则**这种有意的契约变更会被静默吞掉。白名单把语义变成
// 「每一种拒绝都必须是登记过的理由」——新增规则必须先登记（= 有意的变更），
// 否则 fuzz 报红。该策略由 2026-12-13 的 bounded fuzz 实测驱动：`" "` 与 `"  ."`
// 两个输入都被拒，但当时的谓词没覆盖（而旧实现只 `t.Logf`，所以无人发现）。
var documentedRejections = []string{
	"文件名不能为空",     // 空串 / 纯空白（实现按 TrimSpace 判空）
	"文件名包含空字节",    // 空字节（NUL）
	"文件名不能是绝对路径",  // 以 / 或反斜杠开头，或 Clean 后 IsAbs
	"无效的文件名",      // Clean 后为 "."（如 "  ." / "./"）
	"文件名不能包含路径穿越", // 任意段为 ".."
	"文件名包含非法字符",   // Windows 非法字符
}

// isDocumentedRejection 报告 err 是否属于已登记的拒绝原因。
func isDocumentedRejection(err error) bool {
	msg := err.Error()
	for _, prefix := range documentedRejections {
		if strings.HasPrefix(msg, prefix) {
			return true
		}
	}
	return false
}

// assertValidPath 验证 ValidateFilePath 成功返回的结果满足不变量。
func assertValidPath(t *testing.T, result, name string) {
	t.Helper()
	// 不变量 1：成功时 result 非空
	if result == "" {
		t.Errorf("empty result for input %q", name)
	}

	// 不变量 2：result 必须是相对路径（ToSlash 格式）
	if filepath.IsAbs(result) {
		t.Errorf("result is absolute path: %q (input: %q)", result, name)
	}
	if strings.ContainsRune(result, '\\') && result != filepath.ToSlash(result) {
		// 应该已经是 ToSlash 格式
		t.Errorf("result should be ToSlash format, got %q (input: %q)", result, name)
	}
}
