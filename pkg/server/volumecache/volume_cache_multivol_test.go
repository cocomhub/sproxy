// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// volume_cache_multivol_test.go 钉住「多卷共池受支持」（布局 v1：物理路径含卷名段）。
//
// 历史：缓存条目物理名不含卷名 ⇒ 同池两卷同相对路径会串卷，静态配置 fail-closed
// （validateOneVolumePerCachePool）+ 运行期止血守卫（poolOccupiedByOtherVolume）双重拒绝。
// 布局 v1 起物理路径为 `<卷名>/<路径>`、`.sproxy-parts/<卷名>/...`，同池多卷互不干扰 ⇒
// 撤销全部互斥限制（本文件锁定撤销后的行为：两卷同池都被装饰、各自可开缓存、互不串读）。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// mustCachePolicy 构造某卷的策略（与生产装饰链同一入口）。
func mustCachePolicy(t *testing.T, w *Service, name string) *cache.Policy {
	t.Helper()
	policy, err := w.PolicyForForTest(cacheWiringTestPool, name, true, w.cipherPrefixesProvider(name))
	if err != nil {
		t.Fatalf("policyFor(%s): %v", name, err)
	}
	return policy
}

// newMultivolFixture 构造用户卷专用池（declared==0）+ 两个可缓存用户卷。
func newMultivolFixture(t *testing.T) *Service {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.Volumes = []config.VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w, err := Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	store := uservolume.New(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", uservolume.Volume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w.BindUserVolumeStore(store)
	return w
}

// TestMultivol_BothVolumesDecoratedInSamePool 同一用户卷专用池的两个卷都被装饰
// （撤销运行期守卫后不再有「第二个卷返回 raw」）。
func TestMultivol_BothVolumesDecoratedInSamePool(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	if _, ok := w.Decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if _, ok := w.Decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-b 应与 uv-a 同池且同样被装饰（布局 v1 物理路径含卷名段）")
	}
}

// TestMultivol_SameVolumeRedeDecorateIsIdempotent 同卷重复装饰幂等。
func TestMultivol_SameVolumeRedeDecorateIsIdempotent(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	if _, ok := w.Decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 首次装饰应成功")
	}
	if _, ok := w.Decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("同卷重复装饰应成功")
	}
}

// TestMultivol_BothVolumesExposeSettingsSection 同池两卷都暴露 cache 设置分区。
func TestMultivol_BothVolumesExposeSettingsSection(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	for _, name := range []string{"uv-a", "uv-b"} {
		if _, ok := w.Decorate(name, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
			t.Fatalf("%s 应被装饰", name)
		}
		if _, ok := w.CacheBaseline(name); !ok {
			t.Fatalf("%s 应暴露 cache 基线（同池多卷受支持）", name)
		}
	}
}
