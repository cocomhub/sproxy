// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"errors"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpx"
)

// shareByteRange 是分享端点区间响应的闭区间坐标（End 含）。
type shareByteRange struct {
	Start  int64
	End    int64
	Length int64
}

const maxShareRangeParts = 64

var errShareRangeUnsatisfiable = errors.New("share range not satisfiable")

// resolveShareRanges 解析分享 GET 的 Range 头（支持单区间与多区间）。
//
// 返回 (ranges, present, err)：
//   - present=false, err=nil ⇒ 无 Range 头；
//   - err!=nil ⇒ 语法非法 / 全部不可满足 / 区间数超上限（调用方回 416 + `bytes */size`）；
//   - present=true, err=nil ⇒ 需按 206 下发给定区间（len==1 单区间，len>1 multipart）。
//
// 多区间中单个不可满足项按 RFC 忽略；全部不可满足才 416。零长度后缀（`bytes=-0`）经
// httpx 归一化为越界区间 ⇒ 不可满足，避免 ServeContent 的 206 空体 + 倒置 Content-Range。
func resolveShareRanges(header string, size int64) ([]shareByteRange, bool, error) {
	raw := strings.TrimSpace(header)
	if raw == "" {
		return nil, false, nil
	}
	if size <= 0 {
		return nil, false, errShareRangeUnsatisfiable
	}
	body, hasPrefix := strings.CutPrefix(raw, "bytes=")
	if !hasPrefix {
		return nil, false, errShareRangeUnsatisfiable
	}
	parts := strings.Split(body, ",")
	if len(parts) > maxShareRangeParts {
		return nil, false, errShareRangeUnsatisfiable
	}
	out := make([]shareByteRange, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		span, ok := httpx.ParseSingleRangeHeader(httpx.NormalizeRangeHeaderForSize("bytes="+token, size))
		if !ok {
			return nil, false, errShareRangeUnsatisfiable
		}
		rng, err := shareRangeBounds(span, size)
		if err != nil {
			continue // 单个不可满足区间：忽略，继续其它区间
		}
		out = append(out, rng)
	}
	if len(out) == 0 {
		return nil, false, errShareRangeUnsatisfiable
	}
	return out, true, nil
}

func shareRangeBounds(span httpx.SingleRange, size int64) (shareByteRange, error) {
	if span.Start < 0 {
		return suffixShareRange(span.Length, size)
	}
	return explicitShareRange(span, size)
}

func suffixShareRange(n, size int64) (shareByteRange, error) {
	if n <= 0 {
		return shareByteRange{}, errShareRangeUnsatisfiable
	}
	start := max(size-n, 0)
	end := size - 1
	return shareByteRange{Start: start, End: end, Length: end - start + 1}, nil
}

func explicitShareRange(span httpx.SingleRange, size int64) (shareByteRange, error) {
	start := span.Start
	if start < 0 || start >= size {
		return shareByteRange{}, errShareRangeUnsatisfiable
	}
	end := span.End
	if end < 0 || end >= size {
		end = size - 1
	}
	if end < start {
		return shareByteRange{}, errShareRangeUnsatisfiable
	}
	return shareByteRange{Start: start, End: end, Length: end - start + 1}, nil
}
