// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func writeCacheEntryForTest(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data string) {
	t.Helper()
	h, err := pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, err := h.Write([]byte(data)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(int64(len(data)), cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// TestCacheNamespace_OwnerScopedSameNameVolumes 用户维度卷命名空间：跨 owner 同名用户卷的
// 缓存装饰器、物理卷段、失效与设置键均按实例键隔离，互不串策略/条目。
func TestCacheNamespace_OwnerScopedSameNameVolumes(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools = []config.CachePoolConfig{{
			Name:     cacheWiringTestPool,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		}}
	})
	extra := map[string]any{"cache": map[string]any{
		"enabled": true, "pool": cacheWiringTestPool, "persist_private": true,
	}}
	store := uservolume.New(t.TempDir())
	for _, owner := range []string{"alice", "bob"} {
		if err := store.Create(owner, uservolume.Volume{
			Name: "same", Owner: owner, Type: "webdav", Extra: extra,
		}); err != nil {
			t.Fatalf("Create(%s): %v", owner, err)
		}
	}
	w.BindUserVolumeStore(store)
	aliceKey := volume.VolumeInstanceKey("alice", "same")
	bobKey := volume.VolumeInstanceKey("bob", "same")
	w.NoteVolume("alice", volume.Volume{Name: "same", Type: "webdav", Extra: extra})
	w.NoteVolume("bob", volume.Volume{Name: "same", Type: "webdav", Extra: extra})

	cfsA, okA := w.Decorate(aliceKey, &extFS{files: map[string]string{}}).(*cache.CachedFS)
	cfsB, okB := w.Decorate(bobKey, &extFS{files: map[string]string{}}).(*cache.CachedFS)
	if !okA || !okB || cfsA == nil || cfsB == nil || cfsA == cfsB {
		t.Fatalf("跨 owner 同名卷应获得独立缓存装饰器: okA=%v okB=%v", okA, okB)
	}
	segA := volume.CacheVolumeSegment("alice", "same")
	segB := volume.CacheVolumeSegment("bob", "same")
	if segA == segB {
		t.Fatal("跨 owner 同名卷缓存段必须不同")
	}
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	refA := cache.EntryRef{Owner: "alice", Volume: segA, Path: "same/user/a.bin"}
	refB := cache.EntryRef{Owner: "bob", Volume: segB, Path: "same/user/a.bin"}
	writeCacheEntryForTest(t, pool, refA, "alice-data")
	writeCacheEntryForTest(t, pool, refB, "bob-data")
	if _, ok := pool.Lookup(refA); !ok {
		t.Fatal("alice 条目应可查")
	}
	if _, ok := pool.Lookup(refB); !ok {
		t.Fatal("bob 条目应可查")
	}

	// 只失效 alice 的同路径条目，bob 的同名卷条目必须保留（物理隔离）。
	w.InvalidateObject(aliceKey, "same/user/a.bin")
	if _, ok := pool.Lookup(refA); ok {
		t.Fatal("alice 条目应被失效")
	}
	if _, ok := pool.Lookup(refB); !ok {
		t.Fatal("bob 的同名卷条目不得被 alice 失效误清")
	}
	// 整卷失效同样按实例键隔离（bob 的装饰器与条目都必须保留）。
	w.InvalidateVolume(aliceKey)
	if _, ok := pool.Lookup(refB); !ok {
		t.Fatal("整卷失效 alice 不得影响 bob 条目")
	}
	if w.cachedFS(bobKey) == nil || w.cachedFS(aliceKey) != nil {
		t.Fatal("整卷失效应只摘除 alice 装饰器，bob 保留")
	}
	// 设置 store 键按 owner 隔离，且旧按名键不再冲突。
	if cacheSettingsStoreKey(aliceKey) == cacheSettingsStoreKey(bobKey) {
		t.Fatal("跨 owner 同名卷缓存设置键必须不同")
	}
	if got := cacheSettingsStoreKey(aliceKey); got != cacheSettingsStorePrefix+"alice/same" {
		t.Fatalf("设置键 = %q", got)
	}
}

// TestCacheBindings_OwnerScopedRoundTrip 运行期缓存绑定覆盖按 (owner,name) 持久化/恢复。
func TestCacheBindings_OwnerScopedRoundTrip(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {})
	root := t.TempDir()
	w.loadRuntimeBindings(root)
	aliceKey := volume.VolumeInstanceKey("alice", "same")
	bobKey := volume.VolumeInstanceKey("bob", "same")
	w.setRuntimeBinding(aliceKey, cacheWiringTestPool)
	w.setRuntimeBinding(bobKey, cacheWiringTestPool)
	if err := w.saveRuntimeBindings(); err != nil {
		t.Fatalf("saveRuntimeBindings: %v", err)
	}
	w2 := newCacheWiringFixture(t, func(cfg *config.Config) {})
	w2.loadRuntimeBindings(root)
	if got := w2.runtimeBinding(aliceKey); got != cacheWiringTestPool {
		t.Fatalf("alice 绑定恢复 = %q", got)
	}
	if got := w2.runtimeBinding(bobKey); got != cacheWiringTestPool {
		t.Fatalf("bob 绑定恢复 = %q", got)
	}
	w2.setRuntimeBinding(aliceKey, "")
	if err := w2.saveRuntimeBindings(); err != nil {
		t.Fatalf("saveRuntimeBindings(清除): %v", err)
	}
	w3 := newCacheWiringFixture(t, func(cfg *config.Config) {})
	w3.loadRuntimeBindings(root)
	if got := w3.runtimeBinding(aliceKey); got != "" {
		t.Fatalf("alice 清除后不应恢复绑定: %q", got)
	}
	if got := w3.runtimeBinding(bobKey); got != cacheWiringTestPool {
		t.Fatalf("清除 alice 不得影响 bob 绑定: %q", got)
	}
}
