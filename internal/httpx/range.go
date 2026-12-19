// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

// range.go 承载**单区间 Range 头**的解析与「校验流端点提示」装配（唯一实现）。
//
// 为什么需要（2026-12-05 收敛）：`pkg/files`（HTTP 下载）与 `pkg/server/s3`（S3 GET）
// 各写了一份逐字相同的 `singleRangeEnd` + `armVerify`。两处必须**逐字一致**——它们决定
// 「Close 时补不补验尾部半块」，一旦分叉，同一文件的校验行为会随入口而变。
//
// 2026-12-19：新增 `SingleRange`/`ParseSingleRangeHeader` 作为跨度解析唯一实现，供下载
// 路径的请求级 Range 提示（窗口裁剪/精确读/顺序提升）与 `SingleRangeEnd` 共用。

import (
	"math"
	"strconv"
	"strings"
)

// SingleRange 是单区间 `bytes=` 头的跨度表示：
//   - 显式闭区间 `bytes=start-end`：Start=start、End=end、Length=end-start+1；
//   - 开放区间 `bytes=start-`：Start=start、End=-1、Length=0（长度未知）；
//   - 后缀区间 `bytes=-N`：Start=-1、End=-1、Length=N（起点未知，终点为文件尾）。
//
// Length=0 表示长度未知（开放区间或 end 过大导致长度溢出 int64）；调用方不可据此
// 把请求当成小范围（除非按文件大小补全后长度已知）。
type SingleRange struct {
	Start  int64
	End    int64
	Length int64
}

// ParseSingleRangeHeader 解析**单区间** `bytes=` Range 头。
// 多区间、非 bytes 单位、非法/反向/负值、空头一律 ok=false（不猜测、不影响原请求语义）。
func ParseSingleRangeHeader(header string) (SingleRange, bool) {
	raw, hasPrefix := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	if !hasPrefix || strings.Contains(raw, ",") {
		return SingleRange{}, false
	}
	startS, endS, hasDash := strings.Cut(raw, "-")
	if !hasDash {
		return SingleRange{}, false
	}
	startS = strings.TrimSpace(startS)
	endS = strings.TrimSpace(endS)
	if startS == "" {
		// 后缀区间：bytes=-N（N>0）。
		if endS == "" {
			return SingleRange{}, false
		}
		n, err := strconv.ParseInt(endS, 10, 64)
		if err != nil || n <= 0 {
			return SingleRange{}, false
		}
		return SingleRange{Start: -1, End: -1, Length: n}, true
	}
	start, err := strconv.ParseInt(startS, 10, 64)
	if err != nil || start < 0 {
		return SingleRange{}, false
	}
	if endS == "" {
		return SingleRange{Start: start, End: -1, Length: 0}, true
	}
	end, err := strconv.ParseInt(endS, 10, 64)
	if err != nil || end < start {
		return SingleRange{}, false
	}
	length := int64(0)
	if end-start < math.MaxInt64 {
		length = end - start + 1
	}
	return SingleRange{Start: start, End: end, Length: length}, true
}

// NormalizeRangeHeaderForSize 把不可满足的零长度后缀区间（`bytes=-0`，含多区间中的 `-0`）
// 改写为明确的越界起点（`bytes=<size>-`），使 http.ServeContent 返回 416 而不是
// 生成 206 空体 + 起止倒置的 Content-Range。其余情况原样返回。
func NormalizeRangeHeaderForSize(header string, size int64) string {
	raw, hasPrefix := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	if !hasPrefix {
		return header
	}
	for part := range strings.SplitSeq(raw, ",") {
		if !isZeroSuffixRangeToken(strings.TrimSpace(part)) {
			continue
		}
		if size < 0 {
			size = 0
		}
		return "bytes=" + strconv.FormatInt(size, 10) + "-"
	}
	return header
}

// isZeroSuffixRangeToken 报告单个 range token 是否为后缀长度为 0 的 `-0` 形式。
func isZeroSuffixRangeToken(token string) bool {
	if token == "" {
		return false
	}
	startS, endS, hasDash := strings.Cut(token, "-")
	if !hasDash || strings.TrimSpace(startS) != "" {
		return false
	}
	endS = strings.TrimSpace(endS)
	if endS == "" || strings.HasPrefix(endS, "-") {
		return false
	}
	n, err := strconv.ParseInt(endS, 10, 64)
	return err == nil && n == 0
}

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
	if size <= 0 {
		return 0, false
	}
	span, ok := ParseSingleRangeHeader(header)
	if !ok || span.Start < 0 || span.Start >= size {
		return 0, false
	}
	if span.End < 0 || span.End >= size-1 {
		return size, true
	}
	return span.End + 1, true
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
