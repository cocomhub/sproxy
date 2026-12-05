// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

import "testing"

// TestHeaderValues_ProtocolContract 锁定**协议头名的值**：这些是客户端与服务端的线上契约，
// 值一旦变化就是破坏性变更（老客户端/老服务端互不识别）。
//
// 为什么必须锁：头名是**字符串**，拼写/大小写错误不会编译报错，只会让请求头静默失效
// （服务端读不到 → 校验跳过或 404），且只在联调时暴露。
func TestHeaderValues_ProtocolContract(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"HeaderFileChecksum": "X-File-Checksum",
		"HeaderFilePath":     "X-File-Path",
		"HeaderFileMTime":    "X-File-MTime",
		"HeaderFileSize":     "X-File-Size",
		"HeaderFileIsDir":    "X-File-IsDir",
		"HeaderVolume":       "X-Volume",
		"HeaderAutoChunk":    "X-Auto-Chunked",
		"HeaderContentType":  "Content-Type",
	}
	got := map[string]string{
		"HeaderFileChecksum": HeaderFileChecksum,
		"HeaderFilePath":     HeaderFilePath,
		"HeaderFileMTime":    HeaderFileMTime,
		"HeaderFileSize":     HeaderFileSize,
		"HeaderFileIsDir":    HeaderFileIsDir,
		"HeaderVolume":       HeaderVolume,
		"HeaderAutoChunk":    HeaderAutoChunk,
		"HeaderContentType":  HeaderContentType,
	}
	for name, w := range want {
		if g := got[name]; g != w {
			t.Errorf("%s = %q, want %q（协议头名变更属破坏性变更）", name, g, w)
		}
	}
}

// TestHeaderValues_Unique 不同常量不得同值（复制粘贴残留会让两个语义共用一个头名）。
func TestHeaderValues_Unique(t *testing.T) {
	t.Parallel()
	vals := map[string]string{
		HeaderFileChecksum: "HeaderFileChecksum",
		HeaderFilePath:     "HeaderFilePath",
		HeaderFileMTime:    "HeaderFileMTime",
		HeaderFileSize:     "HeaderFileSize",
		HeaderFileIsDir:    "HeaderFileIsDir",
		HeaderVolume:       "HeaderVolume",
		HeaderAutoChunk:    "HeaderAutoChunk",
		HeaderContentType:  "HeaderContentType",
	}
	if len(vals) != 8 {
		t.Fatalf("协议头名出现重复值（8 个常量只剩 %d 个唯一值）: %v", len(vals), vals)
	}
}
