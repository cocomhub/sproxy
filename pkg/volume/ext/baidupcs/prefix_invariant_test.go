// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

// prefix_invariant_test.go 把「**绝不在网盘前缀外写**」钉成可执行断言。
//
// ## 为什么值得单独一组用例
//
// 本后端是唯一会**直接改写用户网盘**的实现。用户在网盘上除了 sproxy 的数据，还有大量
// 自己的文件（照片/文档/视频）。一次写错路径就是**不可撤销的数据事故**：
//   - 覆盖同名文件（sproxy blob 名与用户文件名撞名的概率不为零）；
//   - 删除/重传用户文件（2026-12-03 就发现过「存量 md5 修复会去修用户文件」，见
//     `repair_md5.go` 的 `filterUnreliable`）；
//   - 在用户不知情的位置留下垃圾。
//
// 结构性保证有两条，**都必须有测试守着**（否则某次重构就悄悄失效）：
//  1. `Storage.remotePath` 恒以配置的 `root`（`baidu_root`）为前缀 —— 所有远端操作
//     （读/写/删/列）都经它拼路径，因此「前缀外」在类型层面不可达；
//  2. `sanitizeRemotePath` 拒绝 `..`（路径穿越）与 `*`/`?`（BaiduPCS-Go 会做 glob 展开，
//     可能把别的对象当成目标）。
//
// 两条都是 fail-closed（拒绝优于错误寻址）。

import (
	"path"
	"strings"
	"testing"
)

// TestRemotePath_AlwaysUnderConfiguredRoot 任意 key 拼出的远端路径都必须落在 root 之下。
//
// 覆盖形态：正常相对路径 / 深层路径 / 前导斜杠 / 空 key / 仅斜杠 / 尾斜杠 / 含空格与
// unicode（真实番号与中文目录名）。全部断言「结果以 root 开头」，且**归一后不含 `..`**。
func TestRemotePath_AlwaysUnderConfiguredRoot(t *testing.T) {
	t.Parallel()
	s := newTestStorage(t, newFakeStorageAdapter())
	root := s.root // 测试装配用 "/baidu"；生产为 "/来自：本地电脑/sp" 之类
	if root == "" || root == "/" {
		t.Fatalf("夹具前提不成立：root=%q（本用例要求非根 root 才能验证前缀）", root)
	}

	cases := []string{
		"a",
		"a/b",
		"a/b/c/d/e/f",
		"/a/b",    // 前导斜杠
		"",        // 空 key ⇒ 落到 root 本身
		"/",       // 仅斜杠 ⇒ root
		"a/b/",    // 尾斜杠
		"A-1_b~c", // 合法特殊字符
		"带有 空格 和中文/子目录/文件名",         // unicode + 空格
		"x/y/z/../../../etc/passwd", // 中间含 ..（必须被拒，不得归一穿出去）
		"../../etc/passwd",
		"a/../../b",
		"*",     // glob
		"a/?/b", // glob
	}
	for _, key := range cases {
		got, err := s.remotePath(key)
		if err != nil {
			continue // fail-closed 拒绝 = 可接受结果（下方单独断言拒绝形态）
		}
		// 归一后必须仍在 root 下（prefix 边界：root 本身或 root + "/"）。
		if got != root && !strings.HasPrefix(got, strings.TrimSuffix(root, "/")+"/") {
			t.Errorf("remotePath(%q) = %q，逃出了配置前缀 %q —— 这是「在网盘前缀外写」的直接成因", key, got, root)
		}
		if path.Clean(got) != got {
			t.Errorf("remotePath(%q) = %q 不是归一形态（含 . 或 ..）", key, got)
		}
	}
}

// TestRemotePath_RejectsTraversalAndGlob 穿越与 glob **必须报错**（不是"归一后放行"）。
//
// 为什么不能只靠 `path.Clean`：`path.Clean("a/../b")` = `b`，看起来"没逃出去"，
// 但语义上用户/攻击者表达的是「回到上级」——若将来拼接方式变化（如先拼 root 再 Clean），
// 就会真的穿出去。显式拒绝是唯一稳妥的做法。
func TestRemotePath_RejectsTraversalAndGlob(t *testing.T) {
	t.Parallel()
	s := newTestStorage(t, newFakeStorageAdapter())
	for _, key := range []string{
		"..",
		"../x",
		"a/../b",
		"a/b/../../c",
		"*",
		"a/*",
		"a/?/b",
		"a b/*",
	} {
		if got, err := s.remotePath(key); err == nil {
			t.Errorf("remotePath(%q) 应报错（穿越/glob），却返回了 %q", key, got)
		}
	}
}

// TestSanitizeRemotePath_IdempotentAndAbsolute 归一必须幂等且产出绝对路径。
//
// 幂等性重要：`remotePath` 里 root 与 key 的拼接依赖 sanitize 的输出形态；
// 若 sanitize 不幂等，某些路径会被二次归一成另一个位置（历史上「改名 / 移动」踩过同类问题）。
func TestSanitizeRemotePath_IdempotentAndAbsolute(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"a", "a/b", "/a/b", "a/b/", "", "/"} {
		once, err := sanitizeRemotePath(in)
		if err != nil {
			t.Fatalf("sanitizeRemotePath(%q): %v", in, err)
		}
		if !strings.HasPrefix(once, "/") {
			t.Errorf("sanitizeRemotePath(%q) = %q，应为绝对路径", in, once)
		}
		twice, err := sanitizeRemotePath(once)
		if err != nil {
			t.Fatalf("二次 sanitize(%q): %v", once, err)
		}
		if twice != once {
			t.Errorf("sanitizeRemotePath 不幂等：%q → %q → %q", in, once, twice)
		}
	}
}

// TestRemotePath_RootIsSlashStaysAbsolute root 为 "/"（未限制前缀）时也应产出绝对路径。
//
// 虽不推荐生产这么配（等于全盘可写），但代码必须自洽 —— 否则 root="/" 的分支
// 会成为绕过前缀检查的**静默通道**。
func TestRemotePath_RootIsSlashStaysAbsolute(t *testing.T) {
	t.Parallel()
	ad := newFakeStorageAdapter()
	s := newTestStorage(t, ad)
	s.root = "/"
	got, err := s.remotePath("a/b")
	if err != nil {
		t.Fatalf("remotePath: %v", err)
	}
	if got != "/a/b" {
		t.Fatalf("root=/ 时 remotePath(\"a/b\") = %q，want \"/a/b\"", got)
	}
}
