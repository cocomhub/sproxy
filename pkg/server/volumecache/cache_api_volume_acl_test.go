// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestCacheVolumeAPI_DeniesUnauthorizedPrivateVolume 锁定单卷缓存状态读面也做卷 ACL：
// ClassReader 只保证已认证，不代表可看他人私有卷（此前直接返回缓存条目统计/原因分解）。
func TestCacheVolumeAPI_DeniesUnauthorizedPrivateVolume(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 5, State: cache.StateClean,
	})
	vs := registry.NewSet(
		[]volume.Volume{
			{Name: "main"},
			{Name: "ext", Type: "webdav", DirectLink: true,
				ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"alice": {}}}},
		},
		map[string]*storage.Root{}, nil, nil, "main",
	)
	t.Cleanup(func() { _ = vs.Close() })
	h := withTestVolSet(w, vs)
	// alice（卷所有者）可读。
	req := httptest.NewRequestWithContext(settingsCtx("alice", string(accesskey.RoleUser)),
		http.MethodGet, "/api/cache/volumes/ext", nil)
	rr := httptest.NewRecorder()
	cacheAPIRoutes(h).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("卷所有者读缓存状态应 200，得到 %d body=%s", rr.Code, rr.Body.String())
	}
	// bob（非所有者、非 admin）不得看到他人私有卷缓存统计。
	req = httptest.NewRequestWithContext(settingsCtx("bob", string(accesskey.RoleUser)),
		http.MethodGet, "/api/cache/volumes/ext", nil)
	rr = httptest.NewRecorder()
	cacheAPIRoutes(h).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("越权读他人卷缓存状态应 403，得到 %d body=%s", rr.Code, rr.Body.String())
	}
}
