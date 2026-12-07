// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestMultivol_EnableBothVolumesInSamePool 同池两卷都可通过设置分区开启缓存（无 409 互斥）。
func TestMultivol_EnableBothVolumesInSamePool(t *testing.T) {
	t.Parallel()
	w := newMultivolFixture(t)
	h := newCacheOpsHandlers(t, w)
	vs := registry.NewSet(
		[]volume.Volume{
			{Name: "main"},
			{Name: "uv-a", Type: "webdav"},
			{Name: "uv-b", Type: "webdav"},
		},
		map[string]*storage.Root{}, nil, nil, "main",
	)
	t.Cleanup(func() { _ = vs.Close() })
	h.BindVolumeSet(vs)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	for _, name := range []string{"uv-a", "uv-b"} {
		if _, ok := w.Decorate(name, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
			t.Fatalf("%s 应被装饰", name)
		}
		rr := doSettingsReq(t, cacheSettingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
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
	vs2 := registry.NewSet(
		[]volume.Volume{
			{Name: "main"},
			{Name: "uv-a", Type: "webdav"},
		},
		map[string]*storage.Root{}, nil, nil, "main",
	)
	h.BindVolumeSet(vs2)
	t.Cleanup(func() { _ = h.boundVolSet().Close() })
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	// 未装饰（无 extra.cache）⇒ 无分区 ⇒ 405。
	rr := doSettingsReq(t, cacheSettingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/main/settings/cache", []byte(`{"enabled":true}`))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("未声明缓存的卷 PUT = %d, want 405 body=%s", rr.Code, rr.Body.String())
	}
}
