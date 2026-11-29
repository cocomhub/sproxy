// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_multivol_test.go 钉住「多卷共池运行期止血守卫」：
//
// 缓存条目物理名不含卷名 ⇒ 同一池被两个**启用**卷共用会串卷读写/误删。静态配置已
// fail-closed（validateOneVolumePerCachePool），但用户卷专用池（declared==0）不在静态
// 校验面内 ⇒ 装饰前再拦一次：池已被其它已装饰卷占用时本卷返回 raw 并只 Warn 一次。
//
// 本文件锁定：跳过的卷不暴露 cache 设置分区（与装饰器存在性同源）、同卷幂等重装饰不被
// 自己挡住、关闭态卷**仍占名额**（与静态校验同口径）、开启路径的同池互斥（409）。

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newMultivolFixture 构造用户卷专用池（declared==0）+ 两个可缓存用户卷 + 告警捕获。
func newMultivolFixture(t *testing.T) (*cacheWiring, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	buf := &bytes.Buffer{}
	w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot,
		slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		t.Fatalf("buildCachePools: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	store := NewUserVolumeStore(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", UserVolume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w.bindUserVolumeStore(store)
	return w, buf
}

// TestMultivol_SecondVolumeReturnsRawAndWarnsOnce 用户卷专用池里第二个启用卷返回 raw，
// 且只 Warn 一次（重复装饰不刷屏）。
func TestMultivol_SecondVolumeReturnsRawAndWarnsOnce(t *testing.T) {
	t.Parallel()
	w, buf := newMultivolFixture(t)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	rawB := &extFS{files: map[string]string{}}
	if got := w.decorate("uv-b", rawB); got != rawB {
		t.Fatalf("同池第二个卷应返回 raw，got %T", got)
	}
	_ = w.decorate("uv-b", rawB)
	if n := strings.Count(buf.String(), "暂不支持一池多卷"); n != 1 {
		t.Fatalf("跳过告警应只出现一次，got %d：%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "uv-a") || !strings.Contains(buf.String(), "uv-b") {
		t.Fatalf("告警应同时指出占用卷与被跳过卷：%s", buf.String())
	}
}

// TestMultivol_SameVolumeRedeDecorateIsIdempotent 同卷重复装饰不得被自己的占用挡住。
func TestMultivol_SameVolumeRedeDecorateIsIdempotent(t *testing.T) {
	t.Parallel()
	w, _ := newMultivolFixture(t)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 首次装饰应成功")
	}
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("同卷重复装饰应成功（守卫必须排除当前卷自身）")
	}
}

// TestMultivol_DisabledVolumeStillOccupiesPool 关闭态卷**仍占名额**（与静态校验
// 「enabled:false 的引用同样计数」同口径）。
//
// 为什么不能按启用状态放开：关闭只是开关，装饰器与名下已有条目仍在；若允许第二卷进入，
// 「关闭 → 第二卷进来 → 重新开启」就无窗口地造出两卷启用态（串卷读到错误数据）。
// 宁让新卷提前拿到 raw/409。
func TestMultivol_DisabledVolumeStillOccupiesPool(t *testing.T) {
	t.Parallel()
	w, buf := newMultivolFixture(t)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	cfsA := w.cachedFS("uv-a")
	if cfsA == nil {
		t.Fatal("uv-a 装饰器应已登记")
	}
	cfsA.SetEnabled(false)
	rawB := &extFS{files: map[string]string{}}
	if got := w.decorate("uv-b", rawB); got != rawB {
		t.Fatalf("关闭态的 uv-a 仍应占名额（uv-b 返回 raw），got %T", got)
	}
	if !strings.Contains(buf.String(), "暂不支持一池多卷") {
		t.Fatalf("跳过时应产生告警：%s", buf.String())
	}
}

// TestMultivol_SkippedVolumeHasNoSettingsSection 被跳过的卷没有装饰器 ⇒ 不暴露 cache
// 设置分区（GET 不列出、PUT 405），避免「分区可写但永不生效」。
func TestMultivol_SkippedVolumeHasNoSettingsSection(t *testing.T) {
	t.Parallel()
	w, _ := newMultivolFixture(t)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if _, ok := w.cacheBaseline("uv-b"); ok {
		t.Fatal("被多卷守卫跳过的卷不得暴露 cache 基线（无装饰器可控制）")
	}
	if _, ok := w.cacheBaseline("uv-a"); !ok {
		t.Fatal("实际被装饰的卷应暴露 cache 基线")
	}
	// 判据是「装饰器存在」而非「名额空闲」：名额释放（关闭/删除占用卷）**不会**自动让被
	// 跳过的卷恢复可见——它不会被重新装饰（无触发点），此时列出可写分区会重演
	// 「GET 列出但 PUT 405」的不变式破坏。
	w.cachedFS("uv-a").SetEnabled(false)
	if _, ok := w.cacheBaseline("uv-b"); ok {
		t.Fatal("名额释放不等于自动装饰：被跳过的卷仍不得暴露 cache 基线")
	}
	// 被删除（forgetVolume）后名额真正释放 ⇒ 重新装饰即可接管。
	w.forgetVolume("uv-a")
	if _, ok := w.decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("占用卷删除后 uv-b 应可被装饰")
	}
	if _, ok := w.cacheBaseline("uv-b"); !ok {
		t.Fatal("重新装饰后应暴露 cache 基线")
	}
}

// TestMultivol_SettingsPutRejectedForSkippedVolume 跳过卷的 PUT 返回 405（分区不适用），
// 文案点名占用卷（避免误判为「没配缓存」）。
func TestMultivol_SettingsPutRejectedForSkippedVolume(t *testing.T) {
	t.Parallel()
	w, _ := newMultivolFixture(t)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	h := newCacheOpsHandlers(t, w)
	// 把两个用户卷加进卷集合（可见性门需要）；权限门由 admin ctx 放行。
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
	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/uv-b/settings/cache", []byte(`{"enabled":true}`))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("被跳过卷的 PUT = %d, want 405 body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "已被卷") || !strings.Contains(rr.Body.String(), "uv-a") {
		t.Fatalf("405 文案应点名占用卷：%s", rr.Body.String())
	}
}

// TestMultivol_EnableRejectedWhenPoolOccupied P1：开启路径的同池互斥。
//
// 复现：关闭态卷不占名额的历史口径会放行「关闭 uv-a → 建/装饰 uv-b → 重开 uv-a」，
// 造出两卷启用态（串卷）。现在关闭态也占名额，且开启前再做一次互斥校验（落盘前），
// 手工构造的双启用态重开必须 409 而非成功。
func TestMultivol_EnableRejectedWhenPoolOccupied(t *testing.T) {
	t.Parallel()
	w, _ := newMultivolFixture(t)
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
	store := registry.NewStateSettingsStore(localStateStoreForTest(t))
	w.bindSettingsStore(store)

	// 手工构造「两卷都已装饰」的状态（模拟历史/外部置灰），绕过装饰期守卫。
	rawB := &extFS{files: map[string]string{}}
	cfsB, err := cache.NewCachedFS(rawB, w.pool(cacheWiringTestPool), cache.FSOptions{
		Volume: "uv-b",
		Policy: mustCachePolicy(t, w, "uv-b"),
		Entry:  cache.EntryContext{Private: true},
	})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	cfsB.SetEnabled(false)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	w.rememberCachedFS("uv-b", cfsB)

	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/uv-b/settings/cache", []byte(`{"enabled":true}`))
	if rr.Code != http.StatusConflict {
		t.Fatalf("同池已被占用时开启必须 409，got %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "uv-a") {
		t.Fatalf("409 文案应点名占用卷：%s", rr.Body.String())
	}
	// 落盘前拒绝：不得留下「已持久化但未生效」的开关。
	if _, ver, _ := store.Load(t.Context(), cacheSettingsStoreKey("uv-b")); ver != 0 {
		t.Fatalf("被拒的开启不得持久化，version=%d", ver)
	}
	if cfsB.Enabled() {
		t.Fatal("被拒的开启不得把开关置为启用")
	}
}

// mustCachePolicy 构造某卷的策略（与生产装饰链同一入口）。
func mustCachePolicy(t *testing.T, w *cacheWiring, name string) *cache.Policy {
	t.Helper()
	policy, err := w.policyFor(cacheWiringTestPool, name, true, w.cipherPrefixesProvider(name))
	if err != nil {
		t.Fatalf("policyFor(%s): %v", name, err)
	}
	return policy
}
