// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestPurgeOnDisable_UserVolumeMatchesCacheSegment 用户卷条目按物理卷段（owner+name 哈希）
// 存于缓存池；关闭缓存触发 purge_on_disable 时必须按该段清理，否则 clean 条目永不删、
// 审计误报 clean:0。
func TestPurgeOnDisable_UserVolumeMatchesCacheSegment(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	store := uservolume.New(t.TempDir())
	extra := map[string]any{"cache": map[string]any{
		"enabled": true, "pool": cacheWiringTestPool,
		"persist_private": true, "purge_on_disable": true,
	}}
	if err := store.Create("alice", uservolume.Volume{
		Name: "same", Owner: "alice", Type: "webdav", Extra: extra,
	}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	w.BindUserVolumeStore(store)
	key := volume.VolumeInstanceKey("alice", "same")
	decorated := w.Decorate(key, &extFS{files: map[string]string{}})
	if _, ok := decorated.(*cache.CachedFS); !ok {
		t.Fatalf("用户卷应被缓存装饰，got %T", decorated)
	}
	pool := w.PoolByName(cacheWiringTestPool)
	seg := volume.CacheVolumeSegment("alice", "same")
	ref := seedCacheEntry(t, pool, seg, "alice/user/a.bin", cache.StateClean)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))

	req := httptest.NewRequest(http.MethodPut, "/api/volumes/same/settings/cache", strings.NewReader(`{"enabled":false}`))
	req = req.WithContext(settingsCtx("alice", "user"))
	rec := httptest.NewRecorder()
	w.HandleCacheSettingsPut(rec, req, "same", CacheSettingsSection)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT 关闭缓存 = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("用户卷关闭缓存（purge_on_disable=true）后 clean 条目应被清理")
	}
}
