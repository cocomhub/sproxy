// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// 通用错误消息常量（跨文件共享，避免字符串重复）
//
// 写面族专属的文案随处理器迁入 pkg/files：errMsgOpenFileFailed 在 chunked_response.go，
// errMsgMissingChecksum 在 write.go，
// errMsgSrcChecksumFailed / errMsgCreateParentDirFailed 在 rename.go——三者在本包均已无
// 消费者，故不留副本。headerFileMTime（X-File-MTime）同理：其在本包的最后一个消费者
// （upload 读客户端上报的 mtime）已随上传族迁走，常量归 pkg/files（read.go），本包不留。
const (
	errMsgEmptyFilename      = "文件名不能为空"
	errMsgInvalidFilename    = "无效的文件名"
	errMsgFileNotFound       = "文件不存在"
	errMsgInvalidPath        = "无效的文件路径"
	errMsgSaveFailed         = "保存文件失败"
	errMsgHubNotEnabled      = "hub 未启用"
	errMsgVersioningDisabled = "版本管理未启用"

	// HTTP 头常量
	//
	// 这些头名是**跨端契约**（pkg/client 与 pkg/remote 各自持有同名常量；A 侧按字面读取），
	// 故本包保留自己的副本——与"每端自持协议常量"的既有做法一致。
	headerContentType  = httpx.HeaderContentType
	headerFileChecksum = httpx.HeaderFileChecksum
	headerFileMTime    = httpx.HeaderFileMTime // stat/download 的修改时间（UnixNano）
	// headerContentDisposition 是下载响应文件名头（archive 下载共用）。
	headerContentDisposition = httpx.HeaderContentDisposition

	// Content-Type 值常量
	contentTypeJSON        = httpx.ContentTypeJSON
	contentTypeOctetStream = httpx.ContentTypeOctetStream
	contentTypeTextPlain   = httpx.ContentTypeTextPlain

	// 时间布局与存储/URL 路径前缀（S1192：跨 handler 共享，防拼写漂移）
	timeLayoutDate    = "2006-01-02"
	sharePrefix       = "share/"
	chunkPrefix       = storage.ChunkPrefix
	partSuffix        = storage.PartSuffix
	tarGZExt          = ".tar.gz"
	metaAIDir         = "meta/ai/"
	fileNameCredStore = "credentials.json"
	fileNameDedup     = "dedup.json"

	// 高频错误消息（跨 handler 共享文案）
	//
	// **面向用户的必须中文**（2026-12-03 部署实测）：`volume not allowed` / `invalid request body`
	// / `not found` 会被原样放进 JSON 的 `message`/`error` 与界面横幅 —— 中文界面里出现英文开发者
	// 短语，用户既读不懂也判断不出下一步。仅**日志用**的（如 `msgJSONEncode`）保留英文。
	msgNotFound             = "未找到"
	msgInvalidRequestBody   = "请求体不合法"
	msgBadRequest           = "请求体校验失败"
	msgCredRingMissing      = "凭据 Ring 未装配"
	msgArchiveDirFail       = "创建归档目录失败"
	msgArchiveStatFail      = "读取源文件信息失败"
	msgGroupNotFound        = "任务组不存在"
	msgJSONEncode           = "JSON encode error"
	msgShareInvalid         = "分享链接无效或已过期"
	msgCredGenFailed        = "生成凭据失败"
	msgNonceMissing         = "nonce 池未装配"
	msgAdminLoopbackOnly    = "首个 admin 注册仅限服务器本机回环：请在运行 sproxy 的机器上打开管理页注册（或在本机执行 POST /api/credentials/register）"
	msgStorageQuotaExceeded = "存储配额不足"
	// msgVolumeCapacityExceeded 是**卷级**容量不足（区别于 owner 全局配额）。
	// 部署实测（2026-12-04）：卷 vol_capacity=1KiB 上传 2KB 回「存储配额不足」——
	// 与 owner 配额满同文案，用户不知道是该清理该卷还是整个账号。
	msgVolumeCapacityExceeded = "卷 %q 容量不足"
	msgVolumeNotAllowed       = "卷不可用或无权访问"
	msgMoveFileFailed         = "移动文件失败"
	msgVersionFileMissing     = "版本文件不存在"
	msgVersionFileMissingPF   = "版本文件不存在: "
)
