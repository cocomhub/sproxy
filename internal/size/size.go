// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package size 提供 client 和 server 共享的大小常量，避免魔数与重复定义。
//
// 两类常量，含义不同：
//   - **硬限制**（`DefaultChunkBodyLimit`、`MaxChunkHashBuf`、`CompleteBodyLimit`）：
//     服务器直接使用，不对应任何配置项（禁止配置以避免误配导致 413 或 OOM）；
//   - **默认/建议值**（`UploadBodyLimit`、`DefaultChunkSize`、`DefaultMaxChunkSize`、
//     `AutoChunkThreshold` 等）：未配置时的回落值；其中 `UploadBodyLimit` 可经
//     `max_upload_bytes` 覆盖（`files.WithUploadBodyLimit`），其余为客户端建议值。
package size

const (
	KiB = 1 << 10
	MiB = 1 << 20
	GiB = 1 << 30

	// === 硬限制（不对应任何配置项，禁止配置）===

	// DefaultChunkBodyLimit 是分块上传单块请求体的最大字节数（含 multipart 开销）。
	// 超过此上限的分块请求被拒绝（HTTP 413）。
	DefaultChunkBodyLimit = 64 * MiB

	// MaxChunkHashBuf 是下载分块 hash 计算的最大缓冲字节数。
	// 对应单个 /download/chunk 请求能够返回的最大字节数。
	MaxChunkHashBuf = 64 * MiB

	// CompleteBodyLimit 是 /upload/complete 请求体的最大字节数。
	CompleteBodyLimit = 1 * KiB

	// === 默认/建议值（未配置时的回落）===

	// UploadBodyLimit 是普通（非分块）上传请求体的**默认**上限（1 GiB）。
	// 服务端可经 `max_upload_bytes` 覆盖（`files.WithUploadBodyLimit`）；未配置时超过此值返回 413。
	UploadBodyLimit = 1 * GiB

	// DefaultChunkSize 是默认分块大小（4 MiB）。
	DefaultChunkSize = 4 * MiB

	// DefaultMaxChunkSize 是客户端最大分块大小（64 MiB）。
	DefaultMaxChunkSize = 64 * MiB

	// AutoChunkThreshold 超过此大小的文件自动启用分块上传（100 MiB）。
	AutoChunkThreshold = 100 * MiB

	// MultipartBufSize 是 ParseMultipartForm 的内存缓冲大小（1 MiB）。
	// 超出此大小的文件部分由 stdlib 落临时文件。
	MultipartBufSize = 1 * MiB
)
