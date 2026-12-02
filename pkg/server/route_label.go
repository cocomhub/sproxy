// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// route_label.go 是**请求 → 指标标签**的唯一收敛点（2026-12，设计 §2.2）。
//
// 为什么需要单独一层：`metricsMiddleware` 拿得到 `r.Pattern`（`http.ServeMux` 的
// 模板路径，形如 `GET /api/files`），但：
//   - 未匹配路由时 `r.Pattern` 为空；
//   - 隧道内层由 localMux 分发，主链上的 middleware 拿不到内层 pattern；
//   - 第三方/未来新增的分发方式未必填 Pattern。
//
// 因此统一走 `requestPathLabel`：**优先用 pattern 的路径部分**（最精确且零基数风险），
// 否则回落到 `requestLabelFor(path)`（本文件的收敛实现）。两条路径都产出**模板标签**，
// 保证同一路由的不同实例归一到同一 series。
package server

import (
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
)

// requestPathLabel 返回请求的 per-route 指标标签。
//
// 优先 `r.Pattern`（Go 1.22+ ServeMux 填的模板，如 "GET /api/files/{subdir...}"），
// 去掉方法前缀与参数段后即为稳定标签；无 pattern 时回落到路径收敛。
func requestPathLabel(r *http.Request) string {
	if r == nil {
		return "other"
	}
	if p := patternPath(r.Pattern); p != "" {
		return p
	}
	return metrics.RouteLabelFor(r.URL.Path)
}

// patternPath 从 ServeMux pattern 提取路径模板部分（"GET /api/files" → "/api/files"）。
//
// 返回值仍是**模板**（含 `{id}` 等占位符）——这正是我们想要的稳定标签形态。
func patternPath(pattern string) string {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return ""
	}
	// 形如 "METHOD /path"；无方法前缀时整串就是路径。
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		pattern = strings.TrimSpace(pattern[i+1:])
	}
	if !strings.HasPrefix(pattern, "/") {
		return ""
	}
	return pattern
}
