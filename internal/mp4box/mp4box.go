// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package mp4box 承载 ISO BMFF（MP4/MOV）**box 遍历的最小原语**：读 box 头、算下一个 box 偏移。
//
// 为什么需要（2026-12-05 收敛）：`ffprobe` 探针与 `media/ext/mp4`（关键帧扩展，独立 module）
// 各自实现了一份逐字相同的 box 头解析与偏移推进。box 遍历的边界（size==0 延伸文件尾、
// size==1 的 64 位扩展、越界读取）是**格式规范**而非调用方语义，只应有一份。
//
// 定位：零第三方依赖（仅标准库）⇒ 主仓与各子 module 共用。只做「寻址」，不做解码。
package mp4box

import "io"

// HeaderSize 是普通 box 头的固定字节数（[4B size][4B type]）。
const HeaderSize = 8

// ReadHeader 读 `off` 处的 box 头：返回 size（含头长度）与 4 字符 type。
//
// 越界/读取失败 ⇒ ok=false（调用方据此停止遍历，不得当作「空 box」继续）。
func ReadHeader(r io.ReaderAt, off int64) (size uint64, typ string, ok bool) {
	var hdr [HeaderSize]byte
	if _, err := r.ReadAt(hdr[:], off); err != nil {
		return 0, "", false
	}
	size = uint64(hdr[0])<<24 | uint64(hdr[1])<<16 | uint64(hdr[2])<<8 | uint64(hdr[3])
	return size, string(hdr[4:8]), true
}

// Advance 计算下一个 box 的偏移。返回 (nextOff, stop, ok)：
//   - size==0 ⇒ box 延伸到文件尾（stop=true，遍历结束，ok=false）；
//   - size==1 ⇒ 64 位扩展 size，读 `off+8` 的 8 字节大端整数作为真实 size；
//   - 否则 nextOff = off + size。
//
// 扩展字段读取失败 ⇒ ok=false（fail-closed：偏移不再可信）。
func Advance(r io.ReaderAt, off int64, size uint64) (nextOff int64, stop bool, ok bool) {
	if size == 0 {
		return 0, true, false
	}
	if size == 1 {
		var ext [8]byte
		if _, err := r.ReadAt(ext[:], off+8); err != nil {
			return 0, false, false
		}
		size = uint64(ext[0])<<56 | uint64(ext[1])<<48 | uint64(ext[2])<<40 | uint64(ext[3])<<32 |
			uint64(ext[4])<<24 | uint64(ext[5])<<16 | uint64(ext[6])<<8 | uint64(ext[7])
	}
	return off + int64(size), false, true
}
