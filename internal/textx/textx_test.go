// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package textx

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateRunes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		s    string
		n    int
		suf  string
		want string
	}{
		{"不超长原样", "abc", 5, "...", "abc"},
		{"ASCII 截断", "abcdef", 3, "...", "abc..."},
		{"中文按字符截（不劈字节）", "中文测试串", 3, "…", "中文测…"},
		{"emoji 按字符截", "😀😀😀😀", 2, "", "😀😀"},
		{"n<=0 返回空", "abc", 0, "...", ""},
		{"负 n 返回空", "abc", -1, "...", ""},
		{"suffix 为空不加省略号", "abcdef", 3, "", "abc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := TruncateRunes(c.s, c.n, c.suf); got != c.want {
				t.Fatalf("TruncateRunes(%q,%d,%q) = %q, want %q", c.s, c.n, c.suf, got, c.want)
			}
			// 结果必须是合法 UTF-8（中文/emoji 不得被劈开）——这是本函数存在的理由。
			if !utf8.ValidString(TruncateRunes(c.s, c.n, c.suf)) {
				t.Fatalf("截断结果必须是合法 UTF-8: %q", TruncateRunes(c.s, c.n, c.suf))
			}
		})
	}
}

func TestTruncateWithNotice(t *testing.T) {
	t.Parallel()
	const notice = "……（详情见日志）"
	if got := TruncateWithNotice("短文案", 10, notice); got != "短文案" {
		t.Fatalf("未超长应原样返回, got %q", got)
	}
	got := TruncateWithNotice(strings.Repeat("字", 20), 5, notice)
	if !strings.HasPrefix(got, "字字字字字") || !strings.Contains(got, "详情见日志") {
		t.Fatalf("截断应保留前 5 个字符并追加提示, got %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("截断结果必须是合法 UTF-8: %q", got)
	}
	if got := TruncateWithNotice("abc", 0, notice); got != "" {
		t.Fatalf("maxRunes<=0 应返回空, got %q", got)
	}
}

func TestHasPrefixFold(t *testing.T) {
	t.Parallel()
	cases := []struct {
		s, p string
		want bool
	}{
		{"Hello", "he", true},
		{"HELLO", "he", true},
		{"h", "he", false}, // 短串不得 panic，且必须 false
		{"", "a", false},
		{"a", "", true}, // 空前缀恒真（与 strings.HasPrefix 一致）
		{"中文Abc", "中文a", true},
	}
	for _, c := range cases {
		if got := HasPrefixFold(c.s, c.p); got != c.want {
			t.Fatalf("HasPrefixFold(%q,%q) = %v, want %v", c.s, c.p, got, c.want)
		}
	}
}
