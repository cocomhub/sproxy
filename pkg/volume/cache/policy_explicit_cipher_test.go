// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func explicitPrefixCtx() cache.BuiltinContext {
	return cache.BuiltinContext{
		ExplicitCipherPrefixesProvider: func() []string { return []string{"s"} },
	}
}

// TestPolicy_ExplicitCipherPrefixBypassesBucketGate 锁定「显式声明的密文前缀」语义：
// 操作者用 extra.cache.cipher_prefixes 声明的前缀（装配层已校验它必须落在某 secretdata
// wrapper 的封印子树内）**不受 user 桶判据限制**——密文容器路径形如 `s/<container>/...`，
// 首段不是 user 桶，否则永远无法缓存（生产实测：secretdata target=mydisk/s 时缓存恒不生效）。
func TestPolicy_ExplicitCipherPrefixBypassesBucketGate(t *testing.T) {
	t.Parallel()
	pol, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, explicitPrefixCtx())
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	priv := cache.EntryContext{Private: true}

	if got := pol.Decide("s/container1/abc/blob1", 1<<20, priv); got.Action != cache.ActionCache {
		t.Fatalf("显式密文前缀下应可缓存，got %v", got.Action)
	}
	if got := pol.Decide("other/container/abc/blob", 1<<20, priv); got.Action != cache.ActionNoCache {
		t.Fatalf("前缀之外的非 user 桶仍应排除，got %v", got.Action)
	}
	// 结构性拒绝仍然生效：sidecar 后缀、预留命名空间
	if got := pol.Decide("s/container/x.meta", 1024, priv); got.Action != cache.ActionNoCache {
		t.Fatalf("sidecar 不得因前缀放行被缓存：%v", got.Action)
	}
	if got := pol.Decide("s/.sproxy-parts/x", 1024, priv); got.Action != cache.ActionNoCache {
		t.Fatalf("预留命名空间不得被缓存：%v", got.Action)
	}
}

// TestPolicy_ExplicitCipherPrefixRequiresPrivate 锁定：显式前缀只对**私密卷**生效
// （非私密卷不需要、也不应借这条通道绕过 user 桶判据）。
func TestPolicy_ExplicitCipherPrefixRequiresPrivate(t *testing.T) {
	t.Parallel()
	pol, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, explicitPrefixCtx())
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	if got := pol.Decide("s/container/blob", 1024, cache.EntryContext{Private: false}); got.Action != cache.ActionNoCache {
		t.Fatalf("非私密卷不应借显式前缀放行：%v", got.Action)
	}
}
