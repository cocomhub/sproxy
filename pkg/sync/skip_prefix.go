// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import "io"

// SkipPrefix 把读位置推进 n 字节：可 Seek 的源直接 Seek（O(1)），否则 CopyN 丢弃。
//
// 为什么需要：整流回退（StreamSeeker）与缓存回源（CachedFS.fetchSegment）在没有
// RangeReader 时会打开整文件再跳过前缀。若底层 OpenRead 实际返回可 Seek 的句柄
// （本地文件/解密流等），CopyN 会把前缀全部读出（大 offset 接近整文件）⇒ 随机读/断点
// 续传在文件末尾退化为全量读。Seek 失败必须原样返回（不静默改为读取，避免掩盖定位错误）。
func SkipPrefix(r io.Reader, n int64) error {
	if n <= 0 {
		return nil
	}
	if s, ok := r.(io.Seeker); ok {
		_, err := s.Seek(n, io.SeekStart)
		return err
	}
	_, err := io.CopyN(io.Discard, r, n)
	return err
}
