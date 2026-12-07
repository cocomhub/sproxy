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

// TestPurgeOnDisable_NotConfiguredKeepsEntries 未声明 purge_on_disable ⇒ 关闭保留全部条目。
func TestPurgeOnDisable_NotConfiguredKeepsEntries(t *testing.T) {
	t.Parallel()
	w, _ := newPurgeFixture(t, false)
	h := newCacheOpsHandlers(t, w)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	buf := captureAudit(t, h)
	pool := w.PoolByName(cacheWiringTestPool)
	seedCacheEntry(t, pool, "ext", "alice/user/a.bin", cache.StateClean)

	rr := doSettingsReq(t, cacheSettingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT 关闭 = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("未配置 purge_on_disable 时不得删条目，got %d", got)
	}
	if audit := buf.String(); strings.Contains(audit, "purge=") {
		t.Fatalf("未配置时审计不应出现 purge 片段，got %s", audit)
	}
}
