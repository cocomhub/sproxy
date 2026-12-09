// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package textx 提供**字符串截断**的唯一实现（日志/错误文案/审计摘要共用）。
//
// 为什么需要（2026-12-09 收敛）：仓里有 6 份截断实现，**口径互不相同且多数会劈开 UTF-8**：
//   - `baidupcs#truncate`：`s[:n] + "...")` —— 按**字节**切，中文/emoji 会被切成非法编码，
//     且省略号在 UTF-8 纪律下还可能被下游当替换字符；
//   - `pikpak#truncate`：按字节退到 rune 边界（**不带省略号**）；
//   - `volumecache#truncateIssuesDetail` / `ai.TruncateRunes`：按 rune 切（**一个中文字符算 1**）；
//   - `secretdata#truncateIssueDetail`：按 rune 切 + 追加「详情见日志」提示。
//
// 口径不一致的直接后果：同一段中文错误文案在不同入口被截成不同长度、其中一处还产生非法
// UTF-8（写入 JSON 后变成 `\ufffd`，线上表现为「乱码」）。
package textx

import (
	"strings"
	"unicode/utf8"
)

// TruncateRunes 按 **rune** 截断到 maxRunes 个字符；被截断时追加 suffix。
//
// 参数约定：maxRunes <= 0 ⇒ 返回空串（调用方通常用 0 表示「不要详情」）；
// suffix 传 "" 表示不加省略号（调用方要精确控制文案时用）。
//
// 按 rune 而非字节：中文/emoji 不会被劈成非法编码（JSON 序列化后不会出现 `\ufffd`）。
func TruncateRunes(s string, maxRunes int, suffix string) string {
	if maxRunes <= 0 {
		return ""
	}
	// 快速路径：字节数已不超（ASCII 为主时省一次 []rune 分配）。
	if len(s) <= maxRunes {
		return s
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + suffix
}

// TruncateWithNotice 按 rune 截断，被截断时追加调用方给的 notice（如
// 「…（详情见服务端日志 / sclient volume trace）」）。
//
// 供「错误/审计摘要」使用：既控制长度，又明确告知用户**原文还在日志里**，避免被截断后
// 误以为「服务端只返回这么多信息」。notice 由调用方给：提示里常含具体排查命令，
// 本包不预设文案。
func TruncateWithNotice(s string, maxRunes int, notice string) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return TruncateRunes(s, maxRunes, notice)
}

// HasPrefixFold 报告 s 是否以 prefix 开头（**大小写不敏感**）。
//
// 收敛自多处 `strings.EqualFold(s[:len(prefix)], prefix)` 的写法：那种写法在第 3 个
// 参数上极易写成 `s[:len(prefix)]` 却忘了长度检查（短串 panic）。
func HasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}
