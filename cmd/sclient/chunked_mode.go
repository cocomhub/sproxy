// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import "github.com/cocomhub/sproxy/pkg/client"

// chooseChunkedMode 按 flag 是否显式设置决定分块/单流：
//   - 显式 `--chunked=true/false` 优先（changed=true 时原样返回 flag）；
//   - 未显式设置时，大文件（达到自动阈值）默认分块，小文件/未知大小默认单流。
//
// 显式 false 必须能关闭 >100MiB 自动分块，否则 CLI 无法选择单流下载/上传。
func chooseChunkedMode(flag, changed bool, size int64, sizeKnown bool) bool {
	if changed {
		return flag
	}
	if flag {
		return true
	}
	return sizeKnown && size > 0 && client.ShouldAutoChunk(size)
}
