// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// issue_detail.go：事项 detail 的**长度收敛**（2026-12-06）。
//
// 真机问题：`blob_chunk_missing` / `blob_read_failed` 的 detail 直接拼接了**完整容器路径**
// 与后端原始错误（`baidupcs: not found: <完整远端路径>`）⇒ 单条事项 600–900 字符，
// `sclient issues` 输出被长路径淹没，真正要看的信息（缺几块、哪个分块）反而找不到。
//
// 约定：detail 只保留**可操作事实**（缺块数/分块名/处置建议），容器与后端错误详情留在
// 服务端 **WARN 日志**（按 rel 可检索）；确有需要时用 `sclient volume trace` 下钻。
// 统一上限由 `issueDetailMaxRunes` 控制，避免将来又把长文本拼进来。

import (
	"github.com/cocomhub/sproxy/internal/textx"
)

// issueDetailMaxRunes 是单条事项 detail 的上限（按 Unicode 字符计，避免中文被截半）。
const issueDetailMaxRunes = 320

// issueDetailNotice 是截断时追加的提示：告诉用户原文在服务端日志里、以及怎么看。
const issueDetailNotice = "…（详情见服务端日志 / sclient volume trace）"

// truncateIssueDetail 截断 detail 到上限（按 rune 边界，超限补省略号）。
func truncateIssueDetail(s string) string {
	// 唯一实现在 internal/textx（按 rune 截断 + 「详情见日志」提示）。
	return textx.TruncateWithNotice(s, issueDetailMaxRunes, issueDetailNotice)
}
