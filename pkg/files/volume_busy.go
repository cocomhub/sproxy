// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// volume_busy.go：「卷暂时不可写」→ **503 + Retry-After** 的唯一映射（2026-12-05）。
//
// 背景（真机）：卷索引重建期间写操作被屏障拒绝，但 HTTP 面回的是
//   `500 {"message":"创建目录失败: secretdata: 卷索引重建中（写操作暂不可用，请稍后重试）"}`
// 500 会被监控当成服务端故障、也会让客户端放弃重试；而这是**可重试的暂时状态**。
//
// 判据由卷层自报（`syncpkg.ErrVolumeBusy` 哨兵），本层只做映射——不在 files 里硬编码
// 具体卷实现（分层：files 不认识 secretdata）。

import (
	"errors"
	"net/http"
	"strconv"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// volumeBusyRetryAfterSeconds 是 503 的默认建议重试间隔（索引重建通常数分钟）。
const volumeBusyRetryAfterSeconds = 30

// volumeBusyRetryAfterValue 是同一数值的字符串形态（HTTP 头用）。
const volumeBusyRetryAfterValue = "30"

// asVolumeBusyHTTPError 把「卷暂时不可写」映射为 503（带 Retry-After）；其余错误原样返回。
func asVolumeBusyHTTPError(err error) error {
	if err == nil || !errors.Is(err, syncpkg.ErrVolumeBusy) {
		return err
	}
	return &HTTPError{
		Status:     http.StatusServiceUnavailable,
		Message:    err.Error(),
		RetryAfter: volumeBusyRetryAfterSeconds,
	}
}

// writeHTTPError 回写带状态码的失败（并按需写 `Retry-After` 头）。
//
// 统一入口：任何 `*HTTPError` 都经它回包，避免「有的地方写头、有的地方没写」。
func (s *Service) writeHTTPError(w http.ResponseWriter, he *HTTPError) {
	if he.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(he.RetryAfter))
	}
	s.sendJSON(w, UploadResponse{Success: false, Message: he.Message}, he.Status)
}
