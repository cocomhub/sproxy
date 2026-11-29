// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package matchrule 是「路径正则 + 体积区间 + 优先级」的规则匹配内核（纯函数、仅标准库）。
//
// 它被 shardseal 分块规则引擎与缓存策略共用，避免两处各写一份正则编译与区间判定语义。
// 语义只在这里定义一次：
//   - **路径 = RE2 子串匹配**（直接 regexp.MatchString，不自动加 `^`/`$`）；需要整串语义的
//     调用方自行写 `^...$`；
//   - **体积 = 闭区间**（MinBytes/MaxBytes 为 0 表示该侧不限）；size<0（未知长度）时忽略体积
//     约束、只按路径匹配；
//   - **匹配顺序 = Priority 降序 + 同优先级按声明顺序**（稳定排序），首命中即停。
//
// Compile 同时完成校验与预编译：写路径只做 MatchString，不重复编译正则。
package matchrule

import (
	"fmt"
	"regexp"
	"sort"
)

// Rule 是一条匹配规则：路径正则 + 体积区间 + 优先级。
type Rule struct {
	// Match 是 RE2 表达式，按**子串匹配**（不自动加 ^/$）。
	Match string
	// MinBytes 是体积下界（闭区间，字节）；0 = 该侧不限。
	MinBytes int64
	// MaxBytes 是体积上界（闭区间，字节）；0 = 该侧不限。
	MaxBytes int64
	// Priority 是排序键（大者先）；同 Priority 按声明顺序。
	Priority int
}

// compiledRule 是 Rule 的运行期形态（正则已编译，保留声明下标供上层回映）。
type compiledRule struct {
	rule Rule
	re   *regexp.Regexp
}

// Compiled 是编译后的只读规则快照：构造后不再变化，可被多 goroutine 并发使用。
// nil *Compiled 等价于「无规则」（Resolve 恒不命中）。
type Compiled struct {
	// rules 保持**声明顺序**（下标即 ResolveIndex 的返回语义）。
	rules []compiledRule
	// order 是匹配顺序，元素为声明下标（Priority 降序 + 声明序稳定）。
	order []int
}

// Compile 校验并编译规则集。当前校验仅限正则可编译（其余约束由调用方按自身领域语义补充）；
// 错误信息带规则下标，便于上层精确定位。
func Compile(rules []Rule) (*Compiled, error) {
	out := &Compiled{
		rules: make([]compiledRule, len(rules)),
		order: make([]int, len(rules)),
	}
	for i, r := range rules {
		re, err := regexp.Compile(r.Match)
		if err != nil {
			return nil, fmt.Errorf("规则 %d: 正则 %q 无法编译: %w", i, r.Match, err)
		}
		out.rules[i] = compiledRule{rule: r, re: re}
		out.order[i] = i
	}
	// Priority 降序 + 声明序稳定（SliceStable 保证同 Priority 保持输入顺序）。
	sort.SliceStable(out.order, func(a, b int) bool {
		return out.rules[out.order[a]].rule.Priority > out.rules[out.order[b]].rule.Priority
	})
	return out, nil
}

// Resolve 返回首条命中的规则副本。首命中即停（已按 Priority 降序）。
//
// size<0（未知长度）时忽略体积约束、只按路径匹配。
func (c *Compiled) Resolve(path string, size int64) (Rule, bool) {
	i, ok := c.ResolveIndex(path, size)
	if !ok {
		return Rule{}, false
	}
	return c.rules[i].rule, true
}

// ResolveIndex 与 Resolve 的命中判定一致，但返回命中规则的**声明下标**——上层据此把内核
// 规则映射回自己的扩展字段（如分块模式、缓存动作）。
func (c *Compiled) ResolveIndex(path string, size int64) (int, bool) {
	if c == nil {
		return 0, false
	}
	for _, i := range c.order {
		cr := c.rules[i]
		if !cr.re.MatchString(path) {
			continue
		}
		if !sizeInRange(cr.rule, size) {
			continue
		}
		return i, true
	}
	return 0, false
}

// sizeInRange 判定 size 是否落在规则的体积闭区间内（size<0 视作不参与约束）。
func sizeInRange(r Rule, size int64) bool {
	if size < 0 {
		return true
	}
	if r.MinBytes > 0 && size < r.MinBytes {
		return false
	}
	if r.MaxBytes > 0 && size > r.MaxBytes {
		return false
	}
	return true
}

// Order 返回匹配顺序的声明下标副本（上层按此顺序回显规则）。
func (c *Compiled) Order() []int {
	if c == nil {
		return nil
	}
	out := make([]int, len(c.order))
	copy(out, c.order)
	return out
}

// Len 返回规则条数。
func (c *Compiled) Len() int {
	if c == nil {
		return 0
	}
	return len(c.rules)
}
