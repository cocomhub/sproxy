// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// upload_source.go：`upload --encrypt` 的**唯一实现**（plain 与 chunked 两条路径共用）。
//
// 为什么收敛（2026-12-11 真机）：`--encrypt` 只在 `uploadPlain` 内联处理，`uploadChunked`
// **完全忽略** ⇒ `upload --encrypt --chunked`（或超过自动分块阈值）上传的是**明文**，
// 用户以为已加密（数据保密性风险）。与 `download --decrypt` 忽略路径的缺陷完全对称。

import "os"

// prepareUploadSource 返回**实际要上传的本地路径**与清理函数。
//
//   - 未启用加密 ⇒ 原路径 + no-op 清理；
//   - 启用加密 ⇒ 加密到临时文件（`encryptFileToTemp`）+ 清理函数删除临时文件。
func prepareUploadSource(filePath string, encrypt bool, e2eeKeyHex string) (string, func(), error) {
	noop := func() {}
	if !encrypt {
		return filePath, noop, nil
	}
	key, kerr := e2eeKeyFromHex(e2eeKeyHex)
	if kerr != nil {
		return "", noop, kerr
	}
	encPath, eerr := encryptFileToTemp(filePath, key)
	if eerr != nil {
		return "", noop, eerr
	}
	return encPath, func() { _ = os.Remove(encPath) }, nil
}
