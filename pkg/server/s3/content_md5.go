// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// content_md5.go 实现 S3 PutObject / UploadPart 的 `Content-MD5` 请求体摘要校验
// （AWS 语义：非法/长度不符 ⇒ 400 InvalidDigest；摘要不匹配 ⇒ 400 BadDigest）。
// 写前校验，失败不得落盘/覆盖既有对象。
package s3

import (
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
)

// rejectBadContentMD5 在请求携带 Content-MD5 时校验消息体 MD5；返回 true 表示已回 400。
func rejectBadContentMD5(w http.ResponseWriter, r *http.Request, body []byte) bool {
	raw := strings.TrimSpace(r.Header.Get("Content-MD5"))
	if raw == "" {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(want) != 16 {
		http.Error(w, "s3: Content-MD5 非法", http.StatusBadRequest)
		return true
	}
	if hex.EncodeToString(want) != md5Hex(body) {
		http.Error(w, "s3: Content-MD5 不一致", http.StatusBadRequest)
		return true
	}
	return false
}
