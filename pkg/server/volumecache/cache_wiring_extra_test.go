// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestPurgeOnDisable_CleansCleanAndUnverifiedKeepsAwaitingUpload 关闭时清 clean/unverified、
// 保留 awaiting_upload，且审计带 `purge=clean:<n>`。
func TestPurgeOnDisable_CleansCleanAndUnverifiedKeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	w, cfs := newPurgeFixture(t, true)
	h := newCacheOpsHandlers(t, w)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	buf := captureAudit(t, h)
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	clean := seedCacheEntry(t, pool, "ext", "alice/user/clean.bin", cache.StateClean)
	unverified := seedCacheEntry(t, pool, "ext", "alice/user/unv.bin", cache.StateUnverified)
	localOnly := seedCacheEntry(t, pool, "ext", "alice/user/pending.bin", cache.StateAwaitingUpload)
	if got := len(pool.Entries()); got != 3 {
		t.Fatalf("前置条目数 = %d, want 3", got)
	}

	rr := doSettingsReq(t, cacheSettingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT 关闭 = %d body=%s", rr.Code, rr.Body.String())
	}
	if cfs.Enabled() {
		t.Fatal("关闭应立即作用到装饰器")
	}
	if _, ok := pool.Lookup(clean); ok {
		t.Error("clean 条目应在关闭时被清")
	}
	if _, ok := pool.Lookup(unverified); ok {
		t.Error("unverified 条目应与 clean 一起被清")
	}
	if _, ok := pool.Lookup(localOnly); !ok {
		t.Error("awaiting_upload 是唯一本地副本，关闭时不得清除")
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("关闭后条目数 = %d, want 1（只剩 awaiting_upload）", got)
	}
	if audit := buf.String(); !strings.Contains(audit, `"detail":"enabled=false purge=clean:2"`) {
		t.Fatalf("审计应含清理摘要，got %s", audit)
	}
}

// TestPurgeOnDisable_FailureKeepsPutSuccessful 清理失败（池已关闭 ⇒ ErrPoolClosed）不使
// PUT 失败，审计标注固定类别。
func TestPurgeOnDisable_FailureKeepsPutSuccessful(t *testing.T) {
	t.Parallel()
	w, _ := newPurgeFixture(t, true)
	h := newCacheOpsHandlers(t, w)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	buf := captureAudit(t, h)
	pool := w.PoolByName(cacheWiringTestPool)
	seedCacheEntry(t, pool, "ext", "alice/user/a.bin", cache.StateClean)

	if err := pool.Close(); err != nil {
		t.Fatalf("Close pool: %v", err)
	}
	rr := doSettingsReq(t, cacheSettingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("清理失败不得使 PUT 失败，got %d body=%s", rr.Code, rr.Body.String())
	}
	if audit := buf.String(); !strings.Contains(audit, `purge=error:closed`) {
		t.Fatalf("审计应标注固定失败类别，got %s", audit)
	}
}
