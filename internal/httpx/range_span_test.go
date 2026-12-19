// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

import "testing"

// TestParseSingleRangeHeader 锁定单区间 Range 头的跨度解析：显式闭区间给出长度，
// 开放区间/后缀给出未知端点哨兵，多区间/非法一律 ok=false（不做猜测）。
func TestParseSingleRangeHeader(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		header string
		want   SingleRange
		ok     bool
	}{
		{name: "闭区间", header: "bytes=0-9", want: SingleRange{Start: 0, End: 9, Length: 10}, ok: true},
		{name: "单字节", header: "bytes=0-0", want: SingleRange{Start: 0, End: 0, Length: 1}, ok: true},
		{name: "前导零", header: "bytes=01-02", want: SingleRange{Start: 1, End: 2, Length: 2}, ok: true},
		{name: "非零闭区间", header: "bytes=10-20", want: SingleRange{Start: 10, End: 20, Length: 11}, ok: true},
		{name: "开放到文件尾", header: "bytes=10-", want: SingleRange{Start: 10, End: -1, Length: 0}, ok: true},
		{name: "后缀区间", header: "bytes=-64", want: SingleRange{Start: -1, End: -1, Length: 64}, ok: true},
		{name: "空格容忍", header: " bytes= 10 - 20 ", want: SingleRange{Start: 10, End: 20, Length: 11}, ok: true},
		{name: "最大起点开放", header: "bytes=9223372036854775807-", want: SingleRange{Start: 9223372036854775807, End: -1, Length: 0}, ok: true},
		{name: "最大终点长度溢出保护", header: "bytes=0-9223372036854775807", want: SingleRange{Start: 0, End: 9223372036854775807, Length: 0}, ok: true},
		{name: "最大单字节", header: "bytes=9223372036854775807-9223372036854775807", want: SingleRange{Start: 9223372036854775807, End: 9223372036854775807, Length: 1}, ok: true},
		{name: "终点溢出", header: "bytes=0-9223372036854775808", ok: false},
		{name: "多区间", header: "bytes=0-1,5-6", ok: false},
		{name: "尾逗号多区间", header: "bytes=0-1,", ok: false},
		{name: "非 bytes", header: "items=0-9", ok: false},
		{name: "缺前缀", header: "0-9", ok: false},
		{name: "反向区间", header: "bytes=20-10", ok: false},
		{name: "多余的横线", header: "bytes=0-1-2", ok: false},
		{name: "非法数字", header: "bytes=a-b", ok: false},
		{name: "后缀零", header: "bytes=-0", ok: false},
		{name: "后缀负数", header: "bytes=--1", ok: false},
		{name: "空后缀", header: "bytes=-", ok: false},
		{name: "空值", header: "bytes=", ok: false},
		{name: "空头", header: "", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ParseSingleRangeHeader(tc.header)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("ParseSingleRangeHeader(%q) = (%+v,%v), want (%+v,%v)", tc.header, got, ok, tc.want, tc.ok)
			}
		})
	}
}
