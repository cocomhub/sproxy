// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package httpx 承载**协议常量与 HTTP 头部名的单一来源**。
//
// 为什么需要它（2026-12-05 收敛）：`X-File-Checksum` / `X-File-MTime` 等头名此前在
// `pkg/client`（SDK）与 `pkg/files`（服务端）**各定义一次**，另有若干处直接硬编码字面量。
// 同一个协议常量在两个包里独立定义 ⇒ **改一处漏一处就协议不一致**（客户端发的头名
// 服务端不认识），且这类不一致只会在联调时才暴露。
//
// 定位：纯常量（零依赖、零逻辑）⇒ 任何层都可导入，不引入新的依赖边。
package httpx

// 文件操作协议头名（客户端与服务端**必须一致**）。
const (
	// HeaderFileChecksum 是上传/删除时客户端声明的文件 SHA-256（服务端据此校验后落账）。
	HeaderFileChecksum = "X-File-Checksum"
	// HeaderFilePath 是上传时的目标相对路径（支持子目录）。
	HeaderFilePath = "X-File-Path"
	// HeaderFileMTime 是客户端声明的修改时间（UnixNano）。
	HeaderFileMTime = "X-File-MTime"
	// HeaderFileSize 是响应里返回的文件大小。
	HeaderFileSize = "X-File-Size"
	// HeaderFileIsDir 标记该条目是目录。
	HeaderFileIsDir = "X-File-IsDir"
	// HeaderVolume 是条目所属卷名。
	HeaderVolume = "X-Volume"
	// HeaderAutoChunk 是「普通上传超限（413）」的标记头：客户端据此自动转分块上传。
	// **跨层值契约**（客户端与 files 服务端必须同值，否则自动转分块静默失效）。
	HeaderAutoChunk = "X-Auto-Chunked"
)

// headerContentType 是标准头名（Go 的 net/http 已导出 `http.CanonicalHeaderKey`，但**值**
// 仍需单一来源：拼写错误不会编译报错，只会让请求头静默失效）。
const HeaderContentType = "Content-Type"
