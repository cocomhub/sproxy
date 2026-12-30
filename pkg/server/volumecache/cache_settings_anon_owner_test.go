// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestCacheVolumeSettingsSection_AnonymousOwnerKeyConsistency 无认证（actor 空）读取缓存
// 设置必须与 PUT 的 owner 归一同口径（空 → anonymous）：CacheVolumeSettingsSection 旧实现
// 在 actor 空时 owner 留空，按显示名 resolveKeyFor("", name) 读 cache/<name>；PUT 用
// NormalizeOwner("")=anonymous 读/写 cache/anonymous/<name> ⇒ GET 永远看不到运行期覆盖。
func TestCacheVolumeSettingsSection_AnonymousOwnerKeyConsistency(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {})
	extra := map[string]any{"cache": map[string]any{
		"enabled": true, "pool": cacheWiringTestPool, "persist_private": true,
	}}
	store := uservolume.New(t.TempDir())
	if err := store.Create("anonymous", uservolume.Volume{
		Name: "anonvol", Owner: "anonymous", Type: "webdav", Extra: extra,
	}); err != nil {
		t.Fatalf("Create anonvol: %v", err)
	}
	w.BindUserVolumeStore(store)
	volKey := volume.VolumeInstanceKey("anonymous", "anonvol")
	w.setRuntimeBinding(volKey, cacheWiringTestPool)
	if _, ok := w.Decorate(volKey, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("anonvol 应被缓存装饰")
	}
	settings := registry.NewStateSettingsStore(localStateStoreForTest(t))
	w.BindSettingsStore(settings)
	payload, _ := json.Marshal(map[string]any{"enabled": false})
	if _, err := settings.Save(context.Background(), cacheSettingsStoreKey(volKey), payload, 0); err != nil {
		t.Fatalf("save override: %v", err)
	}
	sec, ok, err := w.CacheVolumeSettingsSection(context.Background(), "anonvol")
	if err != nil || !ok {
		t.Fatalf("CacheVolumeSettingsSection: ok=%v err=%v", ok, err)
	}
	var view cacheSettingsView
	if uerr := json.Unmarshal(sec.Value, &view); uerr != nil {
		t.Fatalf("unmarshal view: %v", uerr)
	}
	if view.Enabled {
		t.Fatalf("无认证读取应看到 anonymous/<name> 的 enabled=false 覆盖，got %+v", view)
	}
}
