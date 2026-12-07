// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

// range_test.go 钉住单区间 Range 解析的边界（2026-12-05 由 pkg/files 与 pkg/server/s3
// 的两份副本收敛为唯一实现）。判据是**独占结束偏移**：调用方拿它做 Close 时补验。

import "testing"

func TestSingleRangeEnd(t *testing.T) {
	t.Parallel()
	const size = 100
	cases := []struct {
		name   string
		header string
		want   int64
		ok     bool
	}{
		{"闭区间", "bytes=0-9", 10, true},
		{"开放区间到文件尾", "bytes=90-", size, true},
		{"末字节", "bytes=99-99", size, true},
		{"越界末尾收敛到 size", "bytes=50-200", size, true},
		{"空格容忍", " bytes= 10 - 20 ", 21, true},
		{"后缀区间不设端点", "bytes=-10", 0, false},
		{"多区间", "bytes=0-1,5-6", 0, false},
		{"非 bytes 单位", "items=0-9", 0, false},
		{"缺前缀", "0-9", 0, false},
		{"反向区间", "bytes=20-10", 0, false},
		{"起始越界", "bytes=100-", 0, false},
		{"非法数字", "bytes=a-b", 0, false},
		{"空头", "", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := SingleRangeEnd(tc.header, size)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("SingleRangeEnd(%q) = (%d,%v), want (%d,%v)", tc.header, got, ok, tc.want, tc.ok)
			}
		})
	}
	// size<=0 一律 ok=false（空文件没有可补验的尾块）。
	if _, ok := SingleRangeEnd("bytes=0-9", 0); ok {
		t.Fatal("size<=0 必须 ok=false")
	}
}

// fakeSetter 记录 SetExpectedEnd 调用（校验流替身）。
type fakeSetter struct {
	end int64
	set bool
}

func (f *fakeSetter) SetExpectedEnd(end int64) { f.end, f.set = end, true }

func TestArmExpectedEnd(t *testing.T) {
	t.Parallel()

	t.Run("单区间：装配", func(t *testing.T) {
		t.Parallel()
		f := &fakeSetter{}
		if !ArmExpectedEnd(f, "bytes=0-9", 100) {
			t.Fatal("支持 Setter 的流必须返回 true")
		}
		if !f.set || f.end != 10 {
			t.Fatalf("必须下发独占结束偏移 10, got set=%v end=%d", f.set, f.end)
		}
	})

	t.Run("多区间：装配但不设端点", func(t *testing.T) {
		t.Parallel()
		f := &fakeSetter{}
		if !ArmExpectedEnd(f, "bytes=0-1,5-6", 100) {
			t.Fatal("支持 Setter 即返回 true（是否设端点是另一回事）")
		}
		if f.set {
			t.Fatal("多区间不得设端点提示")
		}
	})

	t.Run("不支持 Setter：false", func(t *testing.T) {
		t.Parallel()
		if ArmExpectedEnd(struct{}{}, "bytes=0-9", 100) {
			t.Fatal("普通流必须返回 false（Close 错误与完整性无关）")
		}
	})
}
