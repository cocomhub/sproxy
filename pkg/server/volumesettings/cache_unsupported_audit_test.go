// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"
)

// TestHandlePut_CacheWiringNilAuditsDenied 缓存分区未装配返回 405 时也必须留 denied 审计
// （与「后端不支持 SettingsWriter」分支同口径：写面拒绝可追溯）。
func TestHandlePut_CacheWiringNilAuditsDenied(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	rec := putReq(f, volumecache.CacheSettingsSection, `{"enabled":false}`)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("缓存未装配应 405，got %d（%s）", rec.Code, rec.Body.String())
	}
	if len(f.audits) != 1 {
		t.Fatalf("缓存未装配 405 应留 1 条 denied 审计，got %+v", f.audits)
	}
	evt := f.audits[0]
	if evt.Result != auditResultDenied || !strings.HasSuffix(evt.Object, "/"+volumecache.CacheSettingsSection) {
		t.Fatalf("审计结果/分区异常: %+v", evt)
	}
	if !strings.Contains(evt.Detail, "缓存") {
		t.Fatalf("审计 detail 应说明缓存未装配原因: %q", evt.Detail)
	}
}
