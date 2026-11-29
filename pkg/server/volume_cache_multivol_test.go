// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_multivol_test.go 钉住「多卷共池运行期止血守卫」：
//
// 缓存条目物理名不含卷名 ⇒ 同一池被两个**启用**卷共用会串卷读写/误删。静态配置已
// fail-closed（validateOneVolumePerCachePool），但用户卷专用池（declared==0）不在静态
// 校验面内 ⇒ 装饰前再拦一次：池已被其它启用卷占用时本卷返回 raw 并只 Warn 一次。
//
// 本文件锁定：跳过的卷不暴露 cache 设置分区（与装饰器存在性同源）、同卷幂等重装饰不被
// 自己挡住、关闭态卷不占用池名额。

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

// TestMultivol_DisabledVolumeDoesNotOccupyPool 运行期已关闭的卷是纯透传、不产生条目，
// 不占用池名额（锁定该取舍：关闭态卷与第二卷不会串卷）。
//
// 残余风险（已在代码注释记录）：关闭态卷随后被重新开启时，同池会出现两个启用卷；该
// 场景需运维按「一池一卷」规避，收敛方案是物理路径含卷名的后续改动。
func TestMultivol_DisabledVolumeDoesNotOccupyPool(t *testing.T) {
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
	if _, ok := w.decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("关闭态的 uv-a 不应占用池名额，uv-b 应可被装饰")
	}
	if strings.Contains(buf.String(), "暂不支持一池多卷") {
		t.Fatalf("关闭态卷不占名额时不应产生跳过告警：%s", buf.String())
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
	// 关闭 uv-a 释放名额后，uv-b 的基线恢复可见（尚未装饰前由守卫判定为空闲）。
	w.cachedFS("uv-a").SetEnabled(false)
	if _, ok := w.cacheBaseline("uv-b"); !ok {
		t.Fatal("名额释放后被跳过的卷应恢复基线可见")
	}
}

// TestMultivol_SettingsPutRejectedForSkippedVolume 跳过卷的 PUT 返回 405（分区不适用）。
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
}
