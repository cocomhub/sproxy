// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

import (
	"path/filepath"
	"strings"
)

// mediaContentTypes 是**可直接播放/预览的媒体类**扩展名到 Content-Type 的映射。
//
// 只映射视频/音频/位图/字幕（安全类型）；HTML/SVG/JS 等可执行/可渲染类型保持
// application/octet-stream，避免分享直链被浏览器当作可执行内容渲染（XSS / 嗅探风险）。
// 未知扩展名一律回落 application/octet-stream（与既有行为一致）。
var mediaContentTypes = map[string]string{
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".webm": "video/webm",
	".mkv":  "video/x-matroska",
	".avi":  "video/x-msvideo",
	".wmv":  "video/x-ms-wmv",
	".mov":  "video/quicktime",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".mts":  "video/mp2t",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
	".vob":  "video/mpeg",
	".flv":  "video/x-flv",
	".rmvb": "application/vnd.rn-realmedia-vbr",
	".rm":   "application/vnd.rn-realmedia",
	".iso":  "application/x-iso9660-image",
	".mp3":  "audio/mpeg",
	".aac":  "audio/aac",
	".m4a":  "audio/mp4",
	".flac": "audio/flac",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
	".srt":  "application/x-subrip",
	".ass":  "text/x-ssa",
	".ssa":  "text/x-ssa",
	".vtt":  "text/vtt",
}

// ContentTypeForName 按扩展名返回媒体 Content-Type；非媒体/未知类型回落 octet-stream。
func ContentTypeForName(name string) string {
	if ct, ok := mediaContentTypes[strings.ToLower(filepath.Ext(name))]; ok {
		return ct
	}
	return ContentTypeOctetStream
}
