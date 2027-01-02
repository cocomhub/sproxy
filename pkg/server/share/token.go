// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import "strings"

// validShareToken 判定分享 token 是否可用于路径/键拼接（防路径穿越）。
//
// token 由服务端随机生成（32 hex），但访问/撤销端点的 {token} 来自 URL：若直接拼进
// `meta/share/<token>.json` 或 StateStore 键，`../checksums` 会解析到 meta 下其它 JSON，
// Revoke 在 owner 为空（admin/未认证）时会误删该文件。这里拒绝空/点段/路径分隔符/控制字符，
// 其余形态保持兼容（旧测试/导入 token 无需强制 hex）。
func validShareToken(token string) bool {
	if token == "" || token == "." || token == ".." {
		return false
	}
	return !strings.ContainsAny(token, "/\\\x00") && !strings.ContainsFunc(token, func(r rune) bool {
		return r < 0x20
	})
}
