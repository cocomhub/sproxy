// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestPolicy_DecisionReasons 锁定 Decide 的 Reason（诊断缓存「为何不缓存」的依据）：
// 内置排除各自有稳定原因；规则/默认命中分别标记 rule/default。
func TestPolicy_DecisionReasons(t *testing.T) {
	t.Parallel()
	noCache, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionNoCache}, cache.BuiltinContext{})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	withRule, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionNoCache,
		Rules:         []cache.PolicyRule{{Match: "^user/", Action: cache.ActionCache, Part: cache.PartWindow}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatalf("NewPolicy(rule): %v", err)
	}
	cacheDefault, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, cache.BuiltinContext{})
	if err != nil {
		t.Fatalf("NewPolicy(default cache): %v", err)
	}

	tests := []struct {
		name   string
		pol    *cache.Policy
		rel    string
		ctx    cache.EntryContext
		action cache.Action
		reason string
	}{
		{"default", noCache, "user/a", cache.EntryContext{}, cache.ActionNoCache, "default"},
		{"rule", withRule, "user/a", cache.EntryContext{}, cache.ActionCache, "rule"},
		{"default cache", cacheDefault, "user/a", cache.EntryContext{}, cache.ActionCache, "default"},
		{"non user bucket", noCache, "other/a", cache.EntryContext{}, cache.ActionNoCache, "non_user_bucket"},
		{"private not allowed", noCache, "user/a", cache.EntryContext{Private: true}, cache.ActionNoCache, "private_not_allowed"},
		{"meta suffix", noCache, "user/a.meta", cache.EntryContext{}, cache.ActionNoCache, "meta_suffix"},
		{"reserved segment", noCache, "user/.sproxy-parts/x", cache.EntryContext{}, cache.ActionNoCache, "reserved_segment"},
		{"illegal path", noCache, "user/a", cache.EntryContext{IllegalPath: true}, cache.ActionNoCache, "illegal_path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.pol.Decide(tt.rel, 1024, tt.ctx)
			if got.Action != tt.action || got.Reason != tt.reason {
				t.Fatalf("Decide(%q)= action=%v reason=%q, want action=%v reason=%q",
					tt.rel, got.Action, got.Reason, tt.action, tt.reason)
			}
		})
	}
}
