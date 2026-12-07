// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

// range.go 承载**单区间 Range 头**的解析与「校验流端点提示」装配（唯一实现）。
//
// 为什么需要（2026-12-05 收敛）：`pkg/files`（HTTP 下载）与 `pkg/server/s3`（S3 GET）
// 各写了一份逐字相同的 `singleRangeEnd` + `armVerify`。两处必须**逐字一致**——它们决定
// 「Close 时补不补验尾部半块」，一旦分叉，同一文件的校验行为会随入口而变。

import (
	"strconv"
	"strings"
)

// RangeExpectEndSetter 是「可声明本次下发独占结束偏移」的读流能力。
//
// 实现方（如 `pkg/files/meta` 的逐分块校验流）据此在 Close 时补验尾部半块；
// 不实现该能力（普通读流）的 Close 错误与完整性无关。
type RangeExpectEndSetter interface{ SetExpectedEnd(end int64) }

// SingleRangeEnd 解析**单区间** Range 头，返回独占结束偏移（不存在的区间 ⇒ ok=false）：
//   - `bytes=start-end` ⇒ end+1（不超过 size）；
//   - `bytes=start-` ⇒ size；
//   - 后缀区间（`bytes=-N`）、多区间、非法值、size<=0 ⇒ ok=false（不设端点提示）。
//
// `bytes=-N` 之所以不返回区间：它的结束恒为文件尾，EOF 路径已经覆盖，重复声明反而
// 会让校验流对「少读」失去判据。
func SingleRangeEnd(header string, size int64) (end int64, ok bool) {
	raw, hasPrefix := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	if !hasPrefix || strings.Contains(raw, ",") || size <= 0 {
		return 0, false
	}
	startS, endS, hasDash := strings.Cut(raw, "-")
	if !hasDash || strings.TrimSpace(startS) == "" {
		return 0, false
	}
	start, serr := strconv.ParseInt(strings.TrimSpace(startS), 10, 64)
	if serr != nil || start < 0 || start >= size {
		return 0, false
	}
	if strings.TrimSpace(endS) == "" {
		return size, true
	}
	end, eerr := strconv.ParseInt(strings.TrimSpace(endS), 10, 64)
	if eerr != nil || end < start {
		return 0, false
	}
	if end >= size-1 {
		return size, true
	}
	return end + 1, true
}

// ArmExpectedEnd 在 `f` 支持 RangeExpectEndSetter 且请求是单区间 Range 时，声明独占结束偏移。
//
// 返回 true 表示**已装配**（调用方据此把读流 Close 的错误视为校验语义：补验失败要上报）；
// 返回 false 表示无需/无法装配（普通流或多区间请求），Close 错误按普通 IO 错误处理。
func ArmExpectedEnd(f any, rangeHeader string, size int64) bool {
	rv, isSetter := f.(RangeExpectEndSetter)
	if !isSetter {
		return false
	}
	if end, ok := SingleRangeEnd(rangeHeader, size); ok {
		rv.SetExpectedEnd(end)
	}
	return true
}
