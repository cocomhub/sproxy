// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// volume_cache_ttl_test.go 锁定 `policy[].ttl` 的**装配接线**：核对 worker 的 TTLFunc
// 必须按条目所属卷的路由到该卷生效策略（`policyFor`）的 `Decision.TTL`，且每次现算
// （规则/开关变更即时生效）。
//
// 这里只断言接线本身（policyTTL 的返回值语义）；TTL 对核对候选/排序的影响由
// pkg/volume/cache 的 verify_ttl_test.go 锁定。

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestPolicyTTL_RoutesPerVolumeRule 锁定：条目 TTL = 该卷命中规则的 `policy[].ttl`；
// 未命中规则（走默认动作）为 0（退回池核对周期）。
func TestPolicyTTL_RoutesPerVolumeRule(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, func(cfg *config.Config) {
		cfg.CachePools[0].Policy = []config.CachePolicyConfig{{
			Match:    `\.mp4$`,
			Action:   "cache",
			TTL:      30 * time.Minute,
			Priority: 10,
		}}
	})
	// 命中规则：TTL 取自策略。
	if got := w.policyTTL("ext", "alice/user/videos/a.mp4", 1024); got != 30*time.Minute {
		t.Fatalf("命中规则的 TTL = %v，期望 30m", got)
	}
	// 未命中规则：默认动作无 TTL（0 = 按池 ttl_verify）。
	if got := w.policyTTL("ext", "alice/user/videos/a.txt", 1024); got != 0 {
		t.Fatalf("未命中规则的 TTL = %v，期望 0", got)
	}
}

// TestPolicyTTL_VolumeScopedAndUnknownVolumeZero 锁定按卷路由：两卷（各用独立池，规避
// 多卷共池止血守卫）各自规则独立；未知卷 / 未声明缓存的卷返回 0（fail-open）。
func TestPolicyTTL_VolumeScopedAndUnknownVolumeZero(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		rule := []config.CachePolicyConfig{{
			Match: `^alice/user/`, Action: "cache", TTL: 5 * time.Minute, Priority: 10,
		}}
		cfg.CachePools[0].Policy = rule
		cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
			Name:     "pool2",
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
			Policy:   rule,
		})
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{Name: "ext-a", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
			config.VolumeConfig{Name: "ext-b", Type: "webdav", DirectLink: true, Extra: map[string]any{
				"cache": map[string]any{"enabled": true, "pool": "pool2"},
			}},
			// 未声明 extra.cache：不缓存 ⇒ TTL 恒 0。
			config.VolumeConfig{Name: "ext-nocache", Type: "webdav"},
		)
	})
	for _, name := range []string{"ext-a", "ext-b"} {
		if _, ok := w.Decorate(name, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
			t.Fatalf("卷 %q 应被缓存装饰", name)
		}
	}
	for _, name := range []string{"ext-a", "ext-b"} {
		if got := w.policyTTL(name, "alice/user/a.bin", 1); got != 5*time.Minute {
			t.Fatalf("卷 %q 的 TTL = %v，期望 5m", name, got)
		}
	}
	for _, name := range []string{"ext-nocache", "unknown-volume", "main"} {
		if got := w.policyTTL(name, "alice/user/a.bin", 1); got != 0 {
			t.Fatalf("卷 %q 的 TTL = %v，期望 0（不缓存/未知）", name, got)
		}
	}
}

// TestPolicyTTL_ReflectsVolumePrivateContext 锁定 EntryContext 参与判定：私密卷（非直链）
// 在内置规则下恒 nocache ⇒ 其规则 TTL 不生效（返回 0）；persist_private 的直链卷返回规则 TTL。
func TestPolicyTTL_ReflectsVolumePrivateContext(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools[0].Policy = []config.CachePolicyConfig{{
			Match: `\.bin$`, Action: "cache", TTL: 10 * time.Minute, Priority: 10,
		}}
		cfg.Volumes = append(cfg.Volumes,
			// 非直链 ⇒ 私密；未 persist_private ⇒ 内置 nocache。
			config.VolumeConfig{Name: "priv", Type: "webdav", Extra: cacheWiringExtra(false)},
			// 非直链 + persist_private ⇒ 允许缓存。
			config.VolumeConfig{Name: "priv-ok", Type: "webdav", Extra: cacheWiringExtra(true)},
		)
	})
	if got := w.policyTTL("priv", "alice/user/a.bin", 1); got != 0 {
		t.Fatalf("私密卷（未放行）的 TTL = %v，期望 0", got)
	}
	if got := w.policyTTL("priv-ok", "alice/user/a.bin", 1); got != 10*time.Minute {
		t.Fatalf("persist_private 卷的 TTL = %v，期望 10m", got)
	}
}

// TestCacheTTLFunc_DelegatesToPolicyTTL 锁定 worker 注入的 TTLFunc 就是 policyTTL 的
// EntryRef 形态（按 ref.Volume 路由，size 原样透传）。
func TestCacheTTLFunc_DelegatesToPolicyTTL(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, func(cfg *config.Config) {
		cfg.CachePools[0].Policy = []config.CachePolicyConfig{{
			Match: `\.mp4$`, Action: "cache", TTL: time.Minute, Priority: 10,
		}}
	})
	fn := w.cacheTTLFunc()
	hit := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a.mp4"}
	if got := fn(hit, 1); got != time.Minute {
		t.Fatalf("TTLFunc 命中规则 = %v，期望 1m", got)
	}
	miss := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a.txt"}
	if got := fn(miss, 1); got != 0 {
		t.Fatalf("TTLFunc 未命中规则 = %v，期望 0", got)
	}
}
