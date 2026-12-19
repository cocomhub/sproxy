// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"errors"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpx"
)

// shareByteRange 是分享端点单区间响应的闭区间坐标（End 含）。
type shareByteRange struct {
	Start  int64
	End    int64
	Length int64
}

var errShareRangeUnsatisfiable = errors.New("share range not satisfiable")

// resolveShareRange 解析分享 GET 的单区间 Range 头。
//
// 返回 (spec, present, err)：
//   - present=false, err=nil ⇒ 无 Range 或暂不处理的多区间（维持全量 200 旧语义）；
//   - err!=nil ⇒ 不可满足/非法单区间（调用方回 416 + `bytes */size`）；
//   - present=true, err=nil ⇒ 需按 206 下发 [Start,End]。
//
// 零长度后缀（`bytes=-0`）经 httpx 归一化为越界区间 ⇒ 416，避免 ServeContent 的
// 206 空体 + 倒置 Content-Range。
func resolveShareRange(header string, size int64) (shareByteRange, bool, error) {
	raw := strings.TrimSpace(header)
	if raw == "" {
		return shareByteRange{}, false, nil
	}
	if strings.Contains(raw, ",") {
		return shareByteRange{}, false, nil
	}
	if size <= 0 {
		return shareByteRange{}, false, errShareRangeUnsatisfiable
	}
	span, ok := httpx.ParseSingleRangeHeader(httpx.NormalizeRangeHeaderForSize(raw, size))
	if !ok {
		return shareByteRange{}, false, errShareRangeUnsatisfiable
	}
	rng, err := shareRangeBounds(span, size)
	if err != nil {
		return shareByteRange{}, false, err
	}
	return rng, true, nil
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
