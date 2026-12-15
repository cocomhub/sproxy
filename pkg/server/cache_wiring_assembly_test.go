// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/server/volumecache"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestWiring_ConfigVolumeGetsCachedFS 配置卷经真实装配（assembleVolumes）获得 CachedFS：
// 装饰器安装在整卷唯一入口 `capacity.WrapStorageVolume` 内部，VolumeView 链可下探到它。
func TestWiring_ConfigVolumeGetsCachedFS(t *testing.T) {
	// sproxy:serial: 进程级 FS 装饰器（capacity.SetFSDecorator）是全局状态，
	// 本用例验证真实装配路径（assembleVolumes 内部应用装饰器），无法与其他用例并行。
	typ := fmt.Sprintf("cachewire-%d", time.Now().UnixNano())
	registry.RegisterBackend(typ, func(_ context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		return &extBackend{fs: &extFS{files: map[string]string{}}}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })

	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.Volumes = []config.VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: typ, DirectLink: true, Extra: cacheWiringExtra(false)},
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name: cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{
			Path:     t.TempDir(),
			MaxBytes: 1 << 20,
		}},
	}}
	w, err := volumecache.Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("volumecache.Build: %v", err)
	}
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.Install()
	vs, err := assembleVolumes(cfg, testLogger())
	if err != nil {
		t.Fatalf("assembleVolumes: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })
	w.BindVolumeSet(vs)

	view, ok := vs.VolumeView("ext", registry.ViewUser)
	if !ok {
		t.Fatal("VolumeView(ext) 不可用")
	}
	fsys := view
	for {
		if _, ok := fsys.(*cache.CachedFS); ok {
			return
		}
		inner, ok := fsys.(interface{ Inner() syncpkg.FS })
		if !ok {
			break
		}
		next := inner.Inner()
		if next == nil || next == fsys {
			break
		}
		fsys = next
	}
	t.Fatalf("配置卷 ext 的 VolumeView 链内未找到 *cache.CachedFS（链尾 %T）", fsys)
}

// TestWiring_DeleteVolumeInvalidatesCache 卷删除（同名重建前）必须经**真实删除 handler**
// 整卷失效缓存条目，并清除卷事实与密文源登记：否则新卷会命中上一卷的内容（错误数据 + 隐私面）。
func TestWiring_DeleteVolumeInvalidatesCache(t *testing.T) {
	t.Parallel()
	registerUserVolTestBackend()
	cfg := config.Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []config.VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeSvc()
	store := uservolume.New(cfg.StorageRoot)
	h.SetUserVolumeStore(store)

	// 装配缓存池 + 装饰器（真实 wiring）。
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w := newCacheWiringFixture(t, func(c *config.Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.wireUserVolumeSvc()
	t.Cleanup(func() { _ = w.Close() })

	const volName = "uvdel"
	// 建卷（走真实 handler，使 store/Set/缓存事实齐全）。
	mux := userVolWrap(h, "alice")
	body := `{"name":"` + volName + `","type":"` + userVolumeTestType + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("建卷状态 = %d, body=%s", rec.Code, rec.Body.String())
	}
	// 前置：卷事实 & 密文源登记就位（noteVolume 生效）。
	if _, ok := w.VolumeInfo(volName); !ok {
		t.Fatal("前置：建卷后应有卷事实")
	}
	volumeKey := volume.VolumeInstanceKey("alice", volName)
	w.MarkCipherSourceForTest(volumeKey, volumeKey, "alice/user") // 模拟密文源登记（wrapper=卷自身），断言删除时被清除

	// 写一条 clean 缓存条目。
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	ref := cache.EntryRef{Owner: "alice", Volume: volume.CacheVolumeSegment("alice", volName), Path: "alice/user/a.bin"}
	handle, err := pool.BeginWrite(ref, 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, err := handle.Write([]byte("data")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := handle.Commit(4, cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, ok := pool.Lookup(ref); !ok {
		t.Fatal("前置：条目应已落缓存")
	}

	// 真实删除链路。
	req = httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name="+volName, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("删卷状态 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("删卷后旧条目仍可命中（同名重建会读到上一卷内容）")
	}
	if _, ok := w.VolumeInfo(volName); ok {
		t.Error("删卷后卷事实应被清除（w.infos）")
	}
	if got := w.CipherPrefixesForTest(volumeKey); len(got) != 0 {
		t.Errorf("删卷后密文源前缀应被清除（w.cipherSources），got %v", got)
	}
}
