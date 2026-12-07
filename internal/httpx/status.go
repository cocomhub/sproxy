// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

import (
	"errors"
	"net/http"
)

// StatusForError 把**域错误**映射成 HTTP 状态码（唯一实现）：
// 命中任一「不存在」哨兵 ⇒ 404，其余 ⇒ 400（视为客户端请求非法）。
//
// 为什么必须按哨兵、而不是按文案判定：错误文案会本地化/改写，`strings.Contains`
// 之类的匹配会在某次文案调整后**静默退化成 400**——调用方看不出问题，客户端拿到
// 的错误语义却变了（重试策略通常区分 404 与 400）。
//
// 为什么收敛（2026-12-05）：`status := 400; if errors.Is(err, XNotFound) { status = 404 }`
// 这段在 cloudtasks（任务/组 × 取消/恢复/动作）与 sync 任务取消等处**逐字重复**，
// 且有一处同时判断两个哨兵（任务或组不存在）。副本的危险在于新增一种「不存在」时
// 只改到其中几处。
//
// notFound 为空时恒返回 400（调用方没有「不存在」语义）。
func StatusForError(err error, notFound ...error) int {
	for _, sentinel := range notFound {
		if sentinel != nil && errors.Is(err, sentinel) {
			return http.StatusNotFound
		}
	}
	return http.StatusBadRequest
}
