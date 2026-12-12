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
	// HeaderFilePathEnc 是 HeaderFilePath 的**百分号编码**版本（percent-encoded）。
	//
	// 为什么需要：浏览器 fetch 的请求头只接受 ISO-8859-1，中文/日文/emoji 文件名放进
	// HeaderFilePath 会直接抛 TypeError（界面只显示浏览器内部错误）。而 multipart 的
	// `filename` 又被 Go 的 `Part.FileName()` 归一成 `filepath.Base` ⇒ **子目录会丢**。
	// 因此非 Latin-1 路径改走本头（`encodeURIComponent` 的结果全是 ASCII），服务端解码后使用。
	// 两个头同时存在时**以本头为准**。
	HeaderFilePathEnc = "X-File-Path-Enc"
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

// 通用 HTTP 头名（跨包共用；**唯一来源**）。
//
// 收敛背景（2026-12-05）：`headerContentType = "Content-Type"` 此前在 7 个包里各定义一次
// （`pkg/server`、`pkg/server/{cloudtasks,notify,remotefs,s3}`、`pkg/tunnel`、`internal/httpjson`），
// `Content-Disposition` 也另有一份。同一个协议字面量在 N 处独立定义 ⇒ 拼写漂移只会在联调/
// 抓包时才暴露。这些包现在都改为 `const headerX = httpx.HeaderX`（保留本地名，零调用点改动）。
const (
	// HeaderContentDisposition 是下载/导出响应的文件名头。
	HeaderContentDisposition = "Content-Disposition"
	// HeaderContentEncoding 是响应内容编码（gzip 等）。
	HeaderContentEncoding = "Content-Encoding"
	// HeaderContentRange 是区间响应的 `bytes a-b/size`（RFC 7233）。
	HeaderContentRange = "Content-Range"
	// HeaderAcceptRanges 声明服务端支持区间请求（`bytes`）。
	HeaderAcceptRanges = "Accept-Ranges"
	// HeaderETag 是实体校验器（RFC 7232）。
	HeaderETag = "ETag"
	// HeaderLastModified 是资源修改时间（RFC 7232 日期格式）。
	HeaderLastModified = "Last-Modified"
)

// 常用媒体类型（跨包共用；**唯一来源**）。
//
// 收敛背景（2026-12-05，与上面的头名同批）：`contentTypeJSON = "application/json"` 曾在
// 5 个包（`internal/httpjson`、`pkg/server`、`pkg/server/{cloudtasks,notify,remotefs}`）各定义一次，
// `contentTypeOctetStream` 在 3 个包各一份。改为 `const contentTypeX = httpx.ContentTypeX` 别名。
const (
	// ContentTypeJSON 是 JSON 响应/请求体类型。
	ContentTypeJSON = "application/json"
	// ContentTypeOctetStream 是二进制下载类型。
	ContentTypeOctetStream = "application/octet-stream"
	// ContentTypeXML 是 XML 响应类型（S3 网关等）。
	ContentTypeXML = "application/xml"
	// ContentTypeTextPlain 是纯文本响应类型（健康检查/指标）。
	ContentTypeTextPlain = "text/plain; charset=UTF-8"
)
