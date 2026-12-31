// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

// content_disposition.go 是 `Content-Disposition` 头值的**唯一实现**。
//
// 为什么放在 httpx（2026-12-05 收敛）：该函数此前在 `pkg/server/response.go` 与
// `pkg/files/chunked_response.go` **各写一份**，靠"函数体逐字一致"门禁维持同步——
// 而 `pkg/files` 不能 import `pkg/server`（R6 依赖方向），所以两份实现只能靠门禁兜住。
// 收敛到 L0 的 `internal/httpx`（零依赖纯函数）后，两份副本与一致性门禁都可删除：
// **一处实现、一处测试**，改语义只需改一次。

import (
	"mime"
	"net/url"
)

// ContentDisposition 构造 `attachment` 的 Content-Disposition 头值（RFC 6266 + RFC 5987）。
//
// **非 ASCII 文件名只发 `filename*`**（2026-12-04 实测修复）：同时传 `filename` 与
// `filename*` 时 `mime.FormatMediaType` 会把无法编码成 token 的 `filename` 改名成第二个
// `filename*` ⇒ 响应头出现**重复参数**（RFC 6266 只允许一个）；客户端「取第一个 / 取最后
// 一个 / 整头拒绝」各不相同 ⇒ 中文/日文文件名的下载名不可预测。
//
// ASCII 文件名仍同时给 `filename` 与 `filename*`（老客户端兼容）。
func ContentDisposition(filename string) string {
	return contentDisposition("attachment", filename)
}

// ContentDispositionInline 构造 `inline` 的 Content-Disposition 头值（分享直链内联播放/预览用）。
// 文件名参数规则与 ContentDisposition 完全一致（ASCII 双参数、非 ASCII 只发 filename*）。
func ContentDispositionInline(filename string) string {
	return contentDisposition("inline", filename)
}

func contentDisposition(disposition, filename string) string {
	if filename == "" {
		return disposition
	}
	params := map[string]string{"filename*": "UTF-8''" + url.PathEscape(filename)}
	if isASCII(filename) {
		params["filename"] = filename // 传统参数仅在不引入第二个 filename* 时使用
	}
	return mime.FormatMediaType(disposition, params)
}

// isASCII 报告 s 是否全部为 ASCII（决定是否需要传统 `filename` 参数）。
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
