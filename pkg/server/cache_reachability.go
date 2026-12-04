// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// cache_reachability.go —— 把「密文 blob 能否解析回逻辑文件」接到缓存池的**可选**淘汰判定。
//
// 背景（2026-12-04 生产实测 + docs/designs/2026-12-04-cache-unresolved-origin-and-convergence.md）：
// 重复容器 / 绕过程序的外部删除会留下「无归属」的缓存副本（`cache files` 里 `unresolved`）。
// 它们不可读、纯占容量；旧实现只按 LRU 等容量压力慢慢挤掉。
//
// 设计约束（**安全第一**）：
//   - **fail-open**：解析器未装配、解析超时、解析出错（非「确定无归属」）一律视为**可达**
//     —— 判定只决定「先淘汰谁」，错判为不可达会白删一份仍可用的缓存；
//   - **有界**：判定在淘汰候选收集阶段逐文件调用，所以必须便宜 —— 结果带 TTL 缓存，
//     单次解析有超时；
//   - **不参与正确性**：读/写/命中语义完全不看该判定。

import (
	"context"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

const (
	// reachabilityTTL 是单条判定结果的复用窗口：同一文件在窗口内只解析一次。
	//
	// 30s 的取舍：淘汰轮间隔通常 ≥ 1 分钟，窗口内结果足够新；同时避免「每轮都全量解析」。
	reachabilityTTL = 30 * time.Second
	// reachabilityResolveTimeout 是单次解析的超时（解析可能加载容器 meta）。
	reachabilityResolveTimeout = 3 * time.Second
)

// reachabilityCache 是「条目 → 是否可达」的带 TTL 缓存。
type reachabilityCache struct {
	mu   sync.Mutex
	seen map[string]reachabilityVerdict
}

type reachabilityVerdict struct {
	reachable bool
	at        time.Time
}

func newReachabilityCache() *reachabilityCache {
	return &reachabilityCache{seen: map[string]reachabilityVerdict{}}
}

// get 返回缓存命中值；未命中或已过期 ⇒ (false,false)。
func (c *reachabilityCache) get(key string, now time.Time) (reachable, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, hit := c.seen[key]
	if !hit || now.Sub(v.at) > reachabilityTTL {
		return false, false
	}
	return v.reachable, true
}

// put 写入判定结果，并顺带清理过期项（避免无界增长）。
func (c *reachabilityCache) put(key string, reachable bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) > 4096 {
		for k, v := range c.seen {
			if now.Sub(v.at) > reachabilityTTL {
				delete(c.seen, k)
			}
		}
	}
	c.seen[key] = reachabilityVerdict{reachable: reachable, at: now}
}

// cacheReachabilityFunc 是「(卷, 物理路径) → 是否可达」的判定函数。
type cacheReachabilityFunc func(volume, physicalPath string) bool

// cacheReachabilityJudge 构造「缓存条目是否源可达」的判定函数（供 Pool.SetReachabilityJudge）。
//
// 判定规则：
//   - 该物理卷没有登记解析器 ⇒ **可达**（非 secretdata 卷无需判断）；
//   - 解析成功 ⇒ 可达；
//   - 解析失败且原因为 `not_found` ⇒ **不可达**（索引里没有任何文件认领该 blob）；
//   - 其它失败（`meta_missing` / `too_many_candidates` / `ambiguous` / 超时）⇒ **可达**
//     —— 这些可能只是暂时不可读，删掉会丢一份仍可用的缓存。
func (h *Handlers) cacheReachabilityJudge() cacheReachabilityFunc {
	cache := newReachabilityCache()
	return func(volume, physicalPath string) bool {
		binding, ok := h.blobResolverFor(volume)
		if !ok {
			return true
		}
		key := volume + "\x00" + physicalPath
		now := time.Now()
		if v, hit := cache.get(key, now); hit {
			return v
		}
		rel := stripBlobPrefix(physicalPath, binding.Prefix)
		ctx, cancel := context.WithTimeout(context.Background(), reachabilityResolveTimeout)
		_, err := binding.Resolver.ResolveBlob(ctx, rel)
		cancel()
		reachable := err == nil || blobResolveReason(err) != "not_found"
		cache.put(key, reachable, now)
		return reachable
	}
}

// installCacheReachability 在装配完成时把判定注入缓存池（幂等；nil wiring 安全）。
func (h *Handlers) installCacheReachability() {
	if h == nil || h.cacheWiring == nil {
		return
	}
	judge := h.cacheReachabilityJudge()
	h.cacheWiring.SetPoolReachabilityJudge(func(ref cache.EntryRef) bool {
		return judge(ref.Volume, ref.Path)
	})
}
