// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// TestCacheSettings_VersionConflict 锁定 CAS 冲突映射 409。
func TestCacheSettings_VersionConflict(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	store := &conflictSettingsStore{}
	w.BindSettingsStore(store)
	ctx := settingsCtx("boss", string(accesskey.RoleAdmin))
	rr := doSettingsReq(t, cacheSettingsRoutes(h), ctx, http.MethodPut,
		"/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusConflict {
		t.Fatalf("CAS 冲突 = %d, want 409 body=%s", rr.Code, rr.Body.String())
	}
}
