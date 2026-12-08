// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hexstr

import "testing"

func TestIsLowerHexN(t *testing.T) {
	t.Parallel()
	cases := []struct {
		s    string
		n    int
		want bool
	}{
		{"0123456789abcdef", 16, true},
		{"0123456789ABCDEF", 16, false}, // 大写不接受
		{"0123456789abcde", 16, false},  // 长度不足
		{"0123456789abcdef0", 16, false},
		{"", 0, true},
		{"g", 1, false},
		{" ", 1, false},
	}
	for _, c := range cases {
		if got := IsLowerHexN(c.s, c.n); got != c.want {
			t.Fatalf("IsLowerHexN(%q,%d) = %v, want %v", c.s, c.n, got, c.want)
		}
	}
}

func TestIsHexN(t *testing.T) {
	t.Parallel()
	if !IsHexN("0123456789ABCDEF", 16) {
		t.Fatal("大写应被接受（外部输入形态）")
	}
	if IsHexN("0123456789abcde", 16) {
		t.Fatal("长度不符必须 false")
	}
	if IsHexN("0123456789abcdeg", 16) {
		t.Fatal("非 hex 字符必须 false")
	}
}

func TestIsHexRange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		s           string
		min, maxLen int
		want        bool
	}{
		{"abcdef12", 8, 64, true},
		{"ABCDEF12", 8, 64, true},
		{"abcdef1", 8, 64, false},
		{"abcdef12", 16, 64, false},
		{"zzzzzzzz", 8, 64, false},
	}
	for _, c := range cases {
		if got := IsHexRange(c.s, c.min, c.maxLen); got != c.want {
			t.Fatalf("IsHexRange(%q,%d,%d) = %v, want %v", c.s, c.min, c.maxLen, got, c.want)
		}
	}
}

func TestIsHexByte(t *testing.T) {
	t.Parallel()
	for _, c := range []byte{'0', '9', 'a', 'f', 'A', 'F'} {
		if !IsHexByte(c) {
			t.Fatalf("%q 应为 hex", c)
		}
	}
	for _, c := range []byte{'g', 'G', '/', 0} {
		if IsHexByte(c) {
			t.Fatalf("%q 不应为 hex", c)
		}
	}
}
