// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type failingCacheSettingsBinder struct{ err error }

func (f failingCacheSettingsBinder) HandleCacheSettingsPut(http.ResponseWriter, *http.Request, string, string) {
}
func (f failingCacheSettingsBinder) BindSettingsStore(registry.SettingsStore) {}
func (f failingCacheSettingsBinder) CacheVolumeSettingsSection(context.Context, string) (registry.VolumeSettings, bool, error) {
	return registry.VolumeSettings{}, true, f.err
}

// TestHandleDetail_CacheSectionErrorIs500：缓存设置分区读取失败必须 500（不得当作
// 「暂无可调配置」静默 200——collectAll 旧实现吞掉 CacheVolumeSettingsSection 错误）。
func TestHandleDetail_CacheSectionErrorIs500(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	f.svc.cacheWiring = failingCacheSettingsBinder{err: errors.New("settings store boom")}
	req := f.req(http.MethodGet, "/api/volumes/ext/detail", "alice", "", nil)
	req.SetPathValue("name", "ext")
	rec := httptest.NewRecorder()
	f.svc.HandleDetail(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("缓存分区读取失败必须 500，got %d body=%s", rec.Code, rec.Body.String())
	}
	if msg := rec.Body.String(); msg == "" {
		t.Fatal("500 响应体不能为空")
	}
}
