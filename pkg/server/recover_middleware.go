// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// recover_middleware.go 是**最外层 panic 兜底**（2026-12 实测缺陷的修复）。
//
// 为什么需要它（实测证据）：
//   - `net/http` 的默认行为是 recover 后**直接断开连接**（客户端拿到 `EOF`，不是 500），
//     并把堆栈写进 `Server.ErrorLog`（std log → stderr）。配了 `logging.file` 后
//     日志文件里**看不到**这次崩溃；
//   - panic 请求还会跳过 `metricsMiddleware` 的 `RecordRequest`，`/metrics` 里
//     完全没有这次 5xx 的痕迹；
//   - 本仓此前**没有**任何 handler 级 recover（`grep 'recover()' pkg/server/*.go` = 0）。
//
// 语义约定：
//   - `http.ErrAbortHandler` 是**故意**中断响应的哨兵（`pkg/files/read.go`、`pkg/server/s3`
//     用它中止流式响应），必须**原样重新 panic** —— 把它改写成 500 会污染指标并破坏
//     「客户端感知到中断」的语义；
//   - 其它 panic：记 Error（含 panic 值与栈）→ 若响应头未写出则回 500 → 记一次 5xx 指标；
//   - 已写出响应头时只记日志、不再动响应（无法改写状态码，避免破坏已流出的数据）。
package server

import (
	"net/http"
	"runtime/debug"

	"github.com/cocomhub/sproxy/internal/slogutil"
)

// recoverMiddleware 把 handler panic 转成可观测事件（日志 + 500 + 5xx 指标）。
//
// 挂在**最外层**（`metricsMiddleware` 之外）：这样 panic 时本中间件先记 5xx，
// 再交给 `metricsMiddleware` 的 deferred 计数——否则外层会因 panic 直接跳过记账。
func (h *Handlers) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			// 故意中断响应：交回 net/http 原生语义（它只关连接、不写状态码）。
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			log := slogutil.Default(h.logger)
			// 用 Error 级显式记录：std log 桥接后同样落盘，但这里不依赖它——
			// panic 是必须无条件可见的事件（即使日志级别配成 error 也保留）。
			log.ErrorContext(r.Context(), "handler panic（已恢复，返回 500）",
				"panic", rec,
				"method", r.Method,
				"path", r.URL.Path,
				"remote_addr", r.RemoteAddr,
				"stack", string(debug.Stack()))

			if h.metrics != nil {
				h.metrics.RecordRequest(http.StatusInternalServerError)
			}
			// 只在还没写响应头时回 500；已流出的响应无法安全改写。
			if !headerWritten(w) {
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// headerWritten 判断响应头是否已写出。
//
// 依赖**已有**的响应包装器能力：`metricsResponseWriter` / `auditStatusRecorder` /
// `gzipResponseWriter` 都实现了 `wroteHeader` 语义（见各自 `WriteHeader`）。
// 未包装的裸 ResponseWriter（如 `httptest.ResponseRecorder`）无法探测 ⇒ 保守返回 false
// （宁可多发一次 500 也不静默吞崩溃；`http.Error` 对已写头的响应是无害的 no-op）。
func headerWritten(w http.ResponseWriter) bool {
	if p, ok := w.(interface{ WroteHeader() bool }); ok {
		return p.WroteHeader()
	}
	return false
}
