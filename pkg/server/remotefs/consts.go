// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotefs

import "github.com/cocomhub/sproxy/internal/httpx"

// HTTP 头与响应文案常量：跨节点面自己的线上契约（消费者是 pkg/remote 客户端）。
//
// 头名本身**收敛到 **（2026-12-05）：此前本包与  /
// 各持一份同值常量，改一处漏一处就会让跨进程协议两端不一致。 是纯常量包（零依赖），
// 引用它**不引入反向依赖**（R6 约束仍成立）。
const (
	headerContentType  = httpx.HeaderContentType
	headerFileChecksum = httpx.HeaderFileChecksum
	headerFileMTime    = httpx.HeaderFileMTime

	contentTypeJSON        = httpx.ContentTypeJSON
	contentTypeOctetStream = httpx.ContentTypeOctetStream

	msgNotFound = "not found"
)
