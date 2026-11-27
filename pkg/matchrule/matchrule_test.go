// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package matchrule_test

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/matchrule"
)

func TestCompile_ResolveBySubstringAndSize(t *testing.T) {
	t.Parallel()
	c, err := matchrule.Compile([]matchrule.Rule{
		{Match: `\.jpg$`, MaxBytes: 1 << 20, Priority: 10},
		{Match: `^archive/`, Priority: 5},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Resolve("photos/a.jpg", 1024); !ok {
		t.Fatal("expected jpg hit")
	}
	if _, ok := c.Resolve("photos/a.jpg", 2<<20); ok {
		t.Fatal("size must miss")
	}
	if r, ok := c.Resolve("archive/x.zip", 1); !ok || r.Priority != 5 {
		t.Fatal("expected archive hit")
	}
}

func TestCompile_InvalidRegex(t *testing.T) {
	t.Parallel()
	if _, err := matchrule.Compile([]matchrule.Rule{{Match: `(`}}); err == nil {
		t.Fatal("expected error")
	}
}

// TestCompiled_Resolve_SizeClosedInterval 锁定体积闭区间（上下界都含端点，0 = 该侧不限）。
func TestCompiled_Resolve_SizeClosedInterval(t *testing.T) {
	t.Parallel()
	const lo, hi = int64(10), int64(20)
	c, err := matchrule.Compile([]matchrule.Rule{{Match: `.*`, MinBytes: lo, MaxBytes: hi}})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	cases := []struct {
		size int64
		want bool
	}{
		{lo - 1, false},
		{lo, true},
		{15, true},
		{hi, true},
		{hi + 1, false},
	}
	for _, tc := range cases {
		if _, got := c.Resolve("a.bin", tc.size); got != tc.want {
			t.Fatalf("Resolve(size=%d) = %v，期望 %v", tc.size, got, tc.want)
		}
	}
}

// TestCompiled_Resolve_UnlimitedSides 锁定 MinBytes/MaxBytes 为 0 的「该侧不限」语义。
func TestCompiled_Resolve_UnlimitedSides(t *testing.T) {
	t.Parallel()
	c, err := matchrule.Compile([]matchrule.Rule{
		{Match: `^any/`, MaxBytes: 100},
		{Match: `^all/`},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if _, ok := c.Resolve("any/x", 0); !ok {
		t.Fatal("MaxBytes 单侧限制下 size=0 应命中")
	}
	if _, ok := c.Resolve("all/x", 1<<40); !ok {
		t.Fatal("双侧不限应命中任意体积")
	}
}

// TestCompiled_Resolve_NegativeSizeIgnoresBounds 锁定 size<0（未知长度）只按路径匹配。
func TestCompiled_Resolve_NegativeSizeIgnoresBounds(t *testing.T) {
	t.Parallel()
	c, err := matchrule.Compile([]matchrule.Rule{{Match: `^a`, MinBytes: 5, MaxBytes: 10}})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if _, ok := c.Resolve("a.bin", -1); !ok {
		t.Fatal("size<0 应只按路径匹配（忽略体积约束）")
	}
}

// TestCompiled_Resolve_PriorityThenDeclarationOrder 锁定「priority 降序 + 同优先级按声明序」。
func TestCompiled_Resolve_PriorityThenDeclarationOrder(t *testing.T) {
	t.Parallel()
	c, err := matchrule.Compile([]matchrule.Rule{
		{Match: `.*`, Priority: 1},
		{Match: `^a`, Priority: 10},
		{Match: `^ab`, Priority: 10},
		{Match: `^abc`, Priority: 100},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	// ^abc 优先级最高，先命中。
	if r, ok := c.Resolve("abc.bin", 1); !ok || r.Match != `^abc` {
		t.Fatalf("应命中 ^abc，得到 %q ok=%v", r.Match, ok)
	}
	// 去掉最高优先级规则后，同优先级取声明序靠前者（^a 而非 ^ab）。
	c2, err := matchrule.Compile([]matchrule.Rule{
		{Match: `.*`, Priority: 1},
		{Match: `^a`, Priority: 10},
		{Match: `^ab`, Priority: 10},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if r, ok := c2.Resolve("abc.bin", 1); !ok || r.Match != `^a` {
		t.Fatalf("同优先级应取声明序首条，得到 %q ok=%v", r.Match, ok)
	}
}

// TestCompiled_ResolveIndexAndOrder 锁定命中下标与匹配顺序（供上层映射自有字段）。
func TestCompiled_ResolveIndexAndOrder(t *testing.T) {
	t.Parallel()
	c, err := matchrule.Compile([]matchrule.Rule{
		{Match: `.*`, Priority: 1},
		{Match: `^a`, Priority: 10},
		{Match: `^b`, Priority: 5},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if idx, ok := c.ResolveIndex("a.bin", 1); !ok || idx != 1 {
		t.Fatalf("ResolveIndex = %d ok=%v，期望 1/true", idx, ok)
	}
	if _, ok := c.ResolveIndex("zzz", 1); !ok {
		t.Fatal("兜底规则 .* 应命中")
	}
	// 匹配顺序：priority 降序 ⇒ 声明下标依次为 1、2、0。
	want := []int{1, 2, 0}
	got := c.Order()
	if len(got) != len(want) {
		t.Fatalf("Order() 长度 %d，期望 %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Order() = %v，期望 %v", got, want)
		}
	}
	if c.Len() != 3 {
		t.Fatalf("Len() = %d，期望 3", c.Len())
	}
}

// TestCompile_Empty 锁定空规则集：可编译、不命中。
func TestCompile_Empty(t *testing.T) {
	t.Parallel()
	c, err := matchrule.Compile(nil)
	if err != nil {
		t.Fatalf("Compile(nil): %v", err)
	}
	if _, ok := c.Resolve("a", 1); ok {
		t.Fatal("空规则集不应命中")
	}
	if c.Len() != 0 {
		t.Fatalf("Len() = %d，期望 0", c.Len())
	}
}

// TestCompile_ErrorCarriesIndex 锁定编译错误含规则下标（上层据此定位）。
func TestCompile_ErrorCarriesIndex(t *testing.T) {
	t.Parallel()
	_, err := matchrule.Compile([]matchrule.Rule{{Match: `ok`}, {Match: `(`}})
	if err == nil {
		t.Fatal("应报错")
	}
	if !strings.Contains(err.Error(), "规则 1") {
		t.Fatalf("错误信息应含规则下标 1，得到: %v", err)
	}
}
