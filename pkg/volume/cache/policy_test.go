// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestPolicy_BuiltinsAndPrivate 锁定内置规则：非 user 桶（含无桶段路径）一律 nocache；
// 私密卷在未显式允许时 nocache；只有 user 桶且非私密才按默认动作缓存。
func TestPolicy_BuiltinsAndPrivate(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		rel  string
		priv bool
		want cache.Action
	}{
		{"alice/user/a.mp4", false, cache.ActionCache},
		{"alice/meta/credentials.json", false, cache.ActionNoCache},
		{"alice/user/a.mp4", true, cache.ActionNoCache},
		{"audit-archive/x.tar", false, cache.ActionNoCache},
		{"alice/user/a.txt", false, cache.ActionCache},
	}
	for _, c := range cases {
		got := p.Decide(c.rel, 1024, cache.EntryContext{Private: c.priv}).Action
		if got != c.want {
			t.Errorf("%q priv=%v: got %v want %v", c.rel, c.priv, got, c.want)
		}
	}
}

// TestPolicy_UserCannotOverrideBuiltin 锁定内置规则先于用户规则且用户不可覆盖：
// 用户写一条 cache 规则也不能让 meta 桶重新进入缓存。
func TestPolicy_UserCannotOverrideBuiltin(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules:         []cache.PolicyRule{{Match: "meta/", Action: cache.ActionCache}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Decide("alice/meta/x", 1, cache.EntryContext{}).Action != cache.ActionNoCache {
		t.Fatal("builtin must win")
	}
}

// TestPolicy_BuiltinReservedAndSidecar 锁定 sidecar 后缀与 `.sproxy-` 预留段（任一路径段）
// 都先于用户规则判定为 nocache。
func TestPolicy_BuiltinReservedAndSidecar(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules:         []cache.PolicyRule{{Match: ".", Action: cache.ActionCache}}, // 匹配一切
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"alice/user/a.mp4.meta",          // sidecar 后缀
		"alice/user/.sproxy-staging/x",   // staging 预留段
		"alice/user/dir/.sproxy-parts/y", // parts 预留段（不在首段也拒绝）
		"alice/user/.SPROXY-parts/z",     // 大小写不敏感的预留段
	} {
		if got := p.Decide(rel, 1, cache.EntryContext{}).Action; got != cache.ActionNoCache {
			t.Errorf("%q: got %v want nocache", rel, got)
		}
	}
}

// TestPolicy_IllegalPath 锁定非法路径（Windows 非法字符/保留名等由上游判定的信号）
// 一律 nocache，即使用户规则命中为 cache。
func TestPolicy_IllegalPath(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules:         []cache.PolicyRule{{Match: ".", Action: cache.ActionCache}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	got := p.Decide("alice/user/a.mp4", 1, cache.EntryContext{IllegalPath: true}).Action
	if got != cache.ActionNoCache {
		t.Fatalf("illegal path: got %v want nocache", got)
	}
}

// TestPolicy_AllowPrivate 锁定 BuiltinContext.AllowPrivate 是私密卷落盘的唯一开关：
// 置 true 后私密内容才按正常规则缓存。
func TestPolicy_AllowPrivate(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache},
		cache.BuiltinContext{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	got := p.Decide("alice/user/a.mp4", 1, cache.EntryContext{Private: true}).Action
	if got != cache.ActionCache {
		t.Fatalf("AllowPrivate: got %v want cache", got)
	}
	// 允许私密不改变非 user 桶的内置排除。
	if got := p.Decide("alice/meta/x", 1, cache.EntryContext{Private: true}).Action; got != cache.ActionNoCache {
		t.Fatalf("meta bucket with AllowPrivate: got %v want nocache", got)
	}
}

// TestPolicy_UserRuleDecision 锁定用户规则命中后把 Action/Part/TTL 原样带入决策。
func TestPolicy_UserRuleDecision(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{
			Match:    `\.mp4$`,
			Action:   cache.ActionNoCache,
			Part:     cache.PartWhole,
			TTL:      5 * time.Minute,
			Priority: 10,
		}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	d := p.Decide("alice/user/a.mp4", 1024, cache.EntryContext{})
	if d.Action != cache.ActionNoCache || d.Part != cache.PartWhole || d.TTL != 5*time.Minute {
		t.Fatalf("rule decision = %+v", d)
	}
	// 未命中规则走默认：默认 part=window、无 TTL。
	d = p.Decide("alice/user/a.txt", 1024, cache.EntryContext{})
	if d.Action != cache.ActionCache || d.Part != cache.PartWindow || d.TTL != 0 {
		t.Fatalf("default decision = %+v", d)
	}
}

// TestPolicy_DefaultActionNoCache 锁定默认动作可整体关闭缓存，用户规则仍可显式开启。
func TestPolicy_DefaultActionNoCache(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionNoCache,
		Rules:         []cache.PolicyRule{{Match: `\.mp4$`, Action: cache.ActionCache, Priority: 1}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Decide("alice/user/a.txt", 1, cache.EntryContext{}).Action; got != cache.ActionNoCache {
		t.Fatalf("default nocache: got %v", got)
	}
	if got := p.Decide("alice/user/a.mp4", 1, cache.EntryContext{}).Action; got != cache.ActionCache {
		t.Fatalf("rule overrides default: got %v", got)
	}
}

// TestPolicy_PriorityAndDeclarationOrder 锁定用户规则匹配顺序由 matchrule 决定：
// Priority 降序，同优先级按声明顺序。
func TestPolicy_PriorityAndDeclarationOrder(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{
			{Match: `\.bin$`, Action: cache.ActionNoCache, Priority: 0},
			{Match: `\.bin$`, Action: cache.ActionCache, Priority: 5},
		},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Decide("alice/user/a.bin", 1, cache.EntryContext{}).Action; got != cache.ActionCache {
		t.Fatalf("higher priority must win: got %v", got)
	}

	p, err = cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{
			{Match: `\.bin$`, Action: cache.ActionNoCache, Priority: 1},
			{Match: `\.bin$`, Action: cache.ActionCache, Priority: 1},
		},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Decide("alice/user/a.bin", 1, cache.EntryContext{}).Action; got != cache.ActionNoCache {
		t.Fatalf("same priority keeps declaration order: got %v", got)
	}
}

// TestPolicy_SizeRange 锁定体积闭区间约束与「未知长度（size<0）只按路径匹配」。
func TestPolicy_SizeRange(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{
			Match:    `\.mp4$`,
			MinBytes: 100,
			MaxBytes: 200,
			Action:   cache.ActionNoCache,
		}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		size int64
		want cache.Action
	}{
		{99, cache.ActionCache},
		{100, cache.ActionNoCache}, // 闭区间下界
		{200, cache.ActionNoCache}, // 闭区间上界
		{201, cache.ActionCache},
		{-1, cache.ActionNoCache}, // 未知长度忽略体积约束
	}
	for _, c := range cases {
		if got := p.Decide("alice/user/a.mp4", c.size, cache.EntryContext{}).Action; got != c.want {
			t.Errorf("size=%d: got %v want %v", c.size, got, c.want)
		}
	}
}

// TestPolicy_NoBucketSegment 锁定无功能桶段的键（结构判定 ok=false）不进缓存。
func TestPolicy_NoBucketSegment(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"alice/a.mp4", "alice/docs/user/a.mp4"} {
		if got := p.Decide(rel, 1, cache.EntryContext{}).Action; got != cache.ActionNoCache {
			t.Errorf("%q: got %v want nocache", rel, got)
		}
	}
}

// TestPolicy_InvalidConfig 锁定构造期校验：非法正则/动作/分块模式/体积区间都返回错误。
func TestPolicy_InvalidConfig(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  cache.PolicyConfig
	}{
		{"bad regex", cache.PolicyConfig{DefaultAction: cache.ActionCache,
			Rules: []cache.PolicyRule{{Match: "(", Action: cache.ActionCache}}}},
		{"bad default action", cache.PolicyConfig{DefaultAction: cache.Action(99)}},
		{"bad rule action", cache.PolicyConfig{DefaultAction: cache.ActionCache,
			Rules: []cache.PolicyRule{{Match: "x", Action: cache.Action(99)}}}},
		{"bad rule part", cache.PolicyConfig{DefaultAction: cache.ActionCache,
			Rules: []cache.PolicyRule{{Match: "x", Action: cache.ActionCache, Part: cache.PartMode(99)}}}},
		{"negative min", cache.PolicyConfig{DefaultAction: cache.ActionCache,
			Rules: []cache.PolicyRule{{Match: "x", Action: cache.ActionCache, MinBytes: -1}}}},
		{"negative max", cache.PolicyConfig{DefaultAction: cache.ActionCache,
			Rules: []cache.PolicyRule{{Match: "x", Action: cache.ActionCache, MaxBytes: -1}}}},
		{"min above max", cache.PolicyConfig{DefaultAction: cache.ActionCache,
			Rules: []cache.PolicyRule{{Match: "x", Action: cache.ActionCache, MinBytes: 10, MaxBytes: 5}}}},
	}
	for _, c := range cases {
		p, err := cache.NewPolicy(c.cfg, cache.BuiltinContext{})
		if err == nil || p != nil {
			t.Errorf("%s: p=%v err=%v, want (nil, error)", c.name, p, err)
		}
	}
}

// TestPolicy_PrivateNotOverridableByRule 锁定 AllowPrivate=false 时私密条目恒 nocache：
// 即使用户规则显式写 action=cache 也不能让私密内容复活（内置规则先于用户规则）。
func TestPolicy_PrivateNotOverridableByRule(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules:         []cache.PolicyRule{{Match: ".", Action: cache.ActionCache, Priority: 100}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Decide("alice/user/a.mp4", 1, cache.EntryContext{Private: true}).Action; got != cache.ActionNoCache {
		t.Fatalf("private overridden by rule: got %v want nocache", got)
	}
}

// TestPolicy_NilPolicyFailsClosed 锁定 nil *Policy 的 Decide 走 fail-closed（nocache），
// 避免未装配策略时误把内容当作可缓存。
func TestPolicy_NilPolicyFailsClosed(t *testing.T) {
	t.Parallel()
	var p *cache.Policy
	if got := p.Decide("alice/user/a.mp4", 1, cache.EntryContext{}).Action; got != cache.ActionNoCache {
		t.Fatalf("nil policy: got %v want nocache", got)
	}
}

// TestPolicy_EmptyPathFailsClosed 锁定空 rel（无功能桶段）fail-closed 为 nocache。
func TestPolicy_EmptyPathFailsClosed(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Decide("", 1, cache.EntryContext{}).Action; got != cache.ActionNoCache {
		t.Fatalf("empty rel: got %v want nocache", got)
	}
}

// TestPolicy_ConcurrentDecide 锁定只读策略可被多 goroutine 并发使用（配合 -race）。
func TestPolicy_ConcurrentDecide(t *testing.T) {
	t.Parallel()
	p, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules:         []cache.PolicyRule{{Match: `\.mp4$`, Action: cache.ActionNoCache, Priority: 1}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 100; j++ {
				if p.Decide("alice/user/a.mp4", 1, cache.EntryContext{}).Action != cache.ActionNoCache {
					t.Error("concurrent decision changed")
					return
				}
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

// TestPolicy_PrivatePrefixScoped 路径级私密放行：按**前缀自身**的桶归属决定（user 桶才放行），
// 命中后整棵密文子树可缓存（secretdata 容器内是 hash 目录 + blob，无 <owner>/<bucket> 段）；
// 同一卷其余明文路径与 sidecar/非 user 桶继续 nocache。
func TestPolicy_PrivatePrefixScoped(t *testing.T) {
	t.Parallel()
	ctx := cache.EntryContext{Private: true}
	scoped, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache},
		cache.BuiltinContext{AllowPrivatePrefixes: []string{"alice/user/docs"}})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		rel  string
		want cache.Action
	}{
		{"alice/user/docs/dirhash/blobhash", cache.ActionCache}, // 真实容器形态（hash 目录 + blob）
		{"alice/user/docs/dirhash/subhash/blobhash", cache.ActionCache},
		{"alice/user/other/a.bin", cache.ActionNoCache},            // 前缀外明文区：仍私密
		{"alice/user/docsx/a.bin", cache.ActionNoCache},            // 段边界：不是前缀
		{"alice/user/docs/dirhash/blob.meta", cache.ActionNoCache}, // sidecar：内置排除优先
		{"alice/user/docs/.sproxy-staging/x", cache.ActionNoCache}, // 预留命名空间：内置排除优先
	}
	for _, c := range cases {
		if got := scoped.Decide(c.rel, 10, ctx).Action; got != c.want {
			t.Errorf("Decide(%q) = %v, want %v", c.rel, got, c.want)
		}
	}
	// 前缀自身不是 user 桶（meta）⇒ 不放行（即便路径命中）。
	metaPrefix, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache},
		cache.BuiltinContext{AllowPrivatePrefixes: []string{"alice/meta/docs"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := metaPrefix.Decide("alice/meta/docs/x/blob", 10, ctx).Action; got != cache.ActionNoCache {
		t.Fatalf("meta 前缀不应放行私密缓存, got %v", got)
	}
	// 空前缀**不自动放行**（整卷足迹未经形态校验）：user 与非 user 桶都 nocache；
	// 整卷缓存只能由显式 persist_private（AllowPrivate）开启。
	whole, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache},
		cache.BuiltinContext{AllowPrivatePrefixes: []string{""}})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"alice/user/a.bin", "alice/meta/x", "alice/chunk/c"} {
		if got := whole.Decide(rel, 10, ctx).Action; got != cache.ActionNoCache {
			t.Errorf("空前缀不应自动放行 %q, got %v", rel, got)
		}
	}
	// 显式 persist_private（AllowPrivate=true）⇒ 私密放行，但内置桶规则仍生效。
	persist, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache},
		cache.BuiltinContext{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := persist.Decide("alice/user/a.bin", 10, ctx).Action; got != cache.ActionCache {
		t.Errorf("persist_private 应允许 user 桶, got %v", got)
	}
	for _, rel := range []string{"alice/meta/x", "alice/chunk/c"} {
		if got := persist.Decide(rel, 10, ctx).Action; got != cache.ActionNoCache {
			t.Errorf("persist_private 不应放过非 user 桶 %q, got %v", rel, got)
		}
	}
	// 非私密条目不受前缀配置影响（前缀只用于私密放行）。
	if got := scoped.Decide("alice/user/a.bin", 10, cache.EntryContext{}).Action; got != cache.ActionCache {
		t.Fatalf("非私密条目不应受影响, got %v", got)
	}
}
