// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"errors"

	"github.com/cocomhub/sproxy/internal/httpx"
)

// 本包私有的协议/布局常量（原定义在 pkg/server/errors.go，唯一消费者是本网关）。
const (
	headerContentType = httpx.HeaderContentType

	// S3 端点错误消息。
	msgS3VolumeUnavailable = "s3: 卷不可用"
	msgS3Unauth            = "s3: 未认证"
	msgS3AuthFailed        = "s3: 认证失败"
)

// MetaETagKey 是 sidecar `extra` 里存 S3 ETag 的键：写侧（单 PUT / multipart complete）
// 落盘、读侧（HEAD / GET）取用 —— 让 HEAD 与 PUT 响应**恒一致**且无需重算摘要。
//
// 导出是为了让装配层（`pkg/server/s3_wiring.go`）复用同一常量（否则两处字面量会漂移）。
const MetaETagKey = "s3_etag"

// msgS3BucketLifecycleUnsupported 说明「桶 = 已装配卷」：Create/Delete Bucket 一律 501。
const msgS3BucketLifecycleUnsupported = "s3: 不支持创建/删除桶（桶 = 已装配卷，请用卷管理接口）"

// errS3SessionNotFound 表示分块会话不存在 / 不属于请求者 / 与 key 不匹配（统一 404，
// 不泄露他人会话存在性）。
var errS3SessionNotFound = errors.New("s3: 分块会话不存在")
