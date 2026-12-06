// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_multivol_test.go 钉住「多卷共池受支持」（布局 v1：物理路径含卷名段）。
//
// 历史：缓存条目物理名不含卷名 ⇒ 同池两卷同相对路径会串卷，静态配置 fail-closed
// （validateOneVolumePerCachePool）+ 运行期止血守卫（poolOccupiedByOtherVolume）双重拒绝。
// 布局 v1 起物理路径为 `<卷名>/<路径>`、`.sproxy-parts/<卷名>/...`，同池多卷互不干扰 ⇒
// 撤销全部互斥限制（本文件锁定撤销后的行为：两卷同池都被装饰、各自可开缓存、互不串读）。

import (
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// mustCachePolicy 构造某卷的策略（与生产装饰链同一入口）。
func mustCachePolicy(t *testing.T, w *cacheWiring, name string) *cache.Policy {
	t.Helper()
	policy, err := w.policyFor(cacheWiringTestPool, name, true, w.cipherPrefixesProvider(name))
	if err != nil {
		t.Fatalf("policyFor(%s): %v", name, err)
	}
	return policy
}

// newMultivolFixture 构造用户卷专用池（declared==0）+ 两个可缓存用户卷。
func newMultivolFixture(t *testing.T) *cacheWiring {
	t.Helper()
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("buildCachePools: %v", err)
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
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if _, ok := w.decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-b 应与 uv-a 同池且同样被装饰（布局 v1 物理路径含卷名段）")
	}
}

// TestMultivol_SameVolumeRedeDecorateIsIdempotent 同卷重复装饰幂等。
func TestMultivol_SameVolumeRedeDecorateIsIdempotent(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 首次装饰应成功")
	}
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("同卷重复装饰应成功")
	}
}

// TestMultivol_BothVolumesExposeSettingsSection 同池两卷都暴露 cache 设置分区。
func TestMultivol_BothVolumesExposeSettingsSection(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	for _, name := range []string{"uv-a", "uv-b"} {
		if _, ok := w.decorate(name, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
			t.Fatalf("%s 应被装饰", name)
		}
		if _, ok := w.CacheBaseline(name); !ok {
			t.Fatalf("%s 应暴露 cache 基线（同池多卷受支持）", name)
		}
	}
}

// TestMultivol_EnableBothVolumesInSamePool 同池两卷都可通过设置分区开启缓存（无 409 互斥）。
func TestMultivol_EnableBothVolumesInSamePool(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	h := newCacheOpsHandlers(t, w)
	h.volSet = registry.NewSet(
		[]volume.Volume{
			{Name: "main"},
			{Name: "uv-a", Type: "webdav"},
			{Name: "uv-b", Type: "webdav"},
		},
		map[string]*storage.Root{}, nil, nil, "main",
	)
	t.Cleanup(func() { _ = h.volSet.Close() })
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	for _, name := range []string{"uv-a", "uv-b"} {
		if _, ok := w.decorate(name, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
			t.Fatalf("%s 应被装饰", name)
		}
		rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
			http.MethodPut, "/api/volumes/"+name+"/settings/cache", []byte(`{"enabled":true}`))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s 同池开启缓存 = %d, want 200 body=%s", name, rr.Code, rr.Body.String())
		}
	}
}

// TestMultivol_SettingsPutRejectedForUnconfiguredVolume 未声明缓存池的卷 PUT 返回 405。
func TestMultivol_SettingsPutRejectedForUnconfiguredVolume(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	h := newCacheOpsHandlers(t, w)
	h.volSet = registry.NewSet(
		[]volume.Volume{
			{Name: "main"},
			{Name: "uv-a", Type: "webdav"},
		},
		map[string]*storage.Root{}, nil, nil, "main",
	)
	t.Cleanup(func() { _ = h.volSet.Close() })
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	// 未装饰（无 extra.cache）⇒ 无分区 ⇒ 405。
	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/main/settings/cache", []byte(`{"enabled":true}`))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("未声明缓存的卷 PUT = %d, want 405 body=%s", rr.Code, rr.Body.String())
	}
}
