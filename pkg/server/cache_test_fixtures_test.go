// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/volumesettings"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/volumecache"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// cacheWiringTestPool 是测试池名。
const cacheWiringTestPool = "pool1"

// cacheWiringExtra 构造卷 extra 里的 cache 段。
func cacheWiringExtra(persistPrivate bool) map[string]any {
	return map[string]any{"cache": map[string]any{
		"pool":            cacheWiringTestPool,
		"persist_private": persistPrivate,
	}}
}

// newCacheOpsFixture 构造带缓存装饰器的缓存服务。
func newCacheOpsFixture(t *testing.T, mutate func(*config.Config)) (*volumecache.Service, *cache.CachedFS) {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.Volumes = []config.VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 64 << 20}},
	}}
	if mutate != nil {
		mutate(cfg)
	}
	w, err := volumecache.Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { w.Disable() })
	raw := &extFS{files: map[string]string{"alice/user/a.bin": "hello"}}
	decorated := w.Decorate("ext", raw)
	cfs, ok := decorated.(*cache.CachedFS)
	if !ok {
		t.Fatalf("ext 应被缓存装饰，got %T", decorated)
	}
	return w, cfs
}

// newCacheOpsHandlers 给缓存服务注入卷集与请求主体能力，并返回可路由的 Handlers。
func newCacheOpsHandlers(t *testing.T, w *volumecache.Service) *Handlers {
	t.Helper()
	vs := registry.NewSet(
		[]volume.Volume{
			{Name: "main"},
			{Name: "ext", Type: "webdav", DirectLink: true},
		},
		map[string]*storage.Root{}, nil, nil, "main",
	)
	t.Cleanup(func() { _ = vs.Close() })
	w.BindVolumeSet(vs)
	h := &Handlers{cacheWiring: w, logger: testLogger(), volSet: vs, volumeSettings: &volumesettings.Service{}, stateStore: nil}
	// 设置持久化的本地兜底目录与共享后端（与生产装配同源）。
	w.SetDepsForTest(volumecache.Deps{
		VolSet:             func() *registry.Set { return vs },
		RoleOfRequest:      roleOfRequest,
		Owner:              ownerFromRequest,
		NormalizeOwner:     normalizeOwner,
		SettingsStateStore: h.settingsStateStore,
		SettingsStateDir:   h.volumeSettingsStateDir,
		VolumeAllowedFor: func(owner, name string) bool {
			v, ok := vs.ByName(name)
			return ok && v.Authorize(owner)
		},
	})
	h.wireVolumeSettings()
	return h
}

// localStateStoreForTest 返回临时目录的本地状态存储。
func localStateStoreForTest(t *testing.T) state.StateStore {
	t.Helper()
	return state.NewLocalStateStore(t.TempDir(), testLogger())
}

// storeCacheAwaitingUpload 落一条 awaiting_upload 条目。
func storeCacheAwaitingUpload(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte) {
	t.Helper()
	storeCacheEntry(t, pool, ref, data, cache.StateAwaitingUpload)
}

// storeCacheEntry 落一条指定状态的条目。
func storeCacheEntry(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte, state cache.State) {
	t.Helper()
	h, err := pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write(data); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(data)), state); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
}

// findCacheSection 从 settings 回包里取出 `cache` 分区。
func findCacheSection(t *testing.T, body []byte) volumecache.CacheSettingsView {
	t.Helper()
	var resp struct {
		Settings []struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("解析 settings 回包: %v body=%s", err, body)
	}
	for _, s := range resp.Settings {
		if s.Key == "cache" {
			var out volumecache.CacheSettingsView
			if err := json.Unmarshal(s.Value, &out); err != nil {
				t.Fatalf("解析 cache 分区: %v", err)
			}
			return out
		}
	}
	t.Fatalf("回包中没有 cache 分区: %s", body)
	return volumecache.CacheSettingsView{}
}

// cacheSettingsSection 是缓存分区的 key（装配层测试用）。
const cacheSettingsSection = "cache"

var _ = http.MethodGet

// newCacheWiringFixture 构造带真实池的缓存服务（最小可运行装配）。
func newCacheWiringFixture(t *testing.T, mutate func(*config.Config)) *volumecache.Service {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.Volumes = []config.VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	if mutate != nil {
		mutate(cfg)
	}
	w, err := volumecache.Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { w.Disable() })
	return w
}

// stubVerifyViews 是卷视图替身（装配层测试用）。
type stubVerifyViews struct {
	view     *extFS
	byVolume map[string]*extFS
	entry    syncpkg.FS
}

func (s *stubVerifyViews) VolumeView(name string, _ registry.ViewUse) (syncpkg.FS, bool) {
	if s.entry != nil {
		return s.entry, true
	}
	if fs := s.byVolume[name]; fs != nil {
		return fs, true
	}
	if s.view == nil {
		return nil, false
	}
	return s.view, true
}
