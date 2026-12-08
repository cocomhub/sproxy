// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_time_year_e2e_test.go —— 文件列表的「修改时间」跨年必须显示年份。
//
// 缺陷背景（2026-12-07，人工使用体验）：`formatTime` 一律省略年份（`MM-DD HH:mm`），
// 归档里几年前的视频显示「11-24 09:05」，用户无法判断是哪一年（截图/对比时尤其容易误读）。

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FileListShowsYearForOldFiles(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	old := time.Date(2019, 11, 24, 9, 5, 0, 0, time.Local).Unix()
	now := time.Now().Add(-1 * time.Hour).Unix()
	body := `{"files":[` +
		`{"name":"old.mp4","size":1,"is_dir":false,"mod_time":` + strconv.FormatInt(old*1e9, 10) + `,"checksum":"c1"},` +
		`{"name":"new.mp4","size":1,"is_dir":false,"mod_time":` + strconv.FormatInt(now*1e9, 10) + `,"checksum":"c2"}` +
		`],"total":2}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 旧文件行：必须带年份 2019。
	oldRow := page.Locator("#v2-file-body tr", playwright.PageLocatorOptions{HasText: "old.mp4"})
	oldText, err := oldRow.TextContent()
	if err != nil {
		t.Fatalf("读旧文件行: %v", err)
	}
	if !strings.Contains(oldText, "2019-11-24") {
		t.Fatalf("跨年的修改时间必须带年份（期望含 2019-11-24）: %q", oldText)
	}
	// 当年文件行：保持 MM-DD HH:mm（不带年份，省宽度）。
	newRow := page.Locator("#v2-file-body tr", playwright.PageLocatorOptions{HasText: "new.mp4"})
	newText, err := newRow.TextContent()
	if err != nil {
		t.Fatalf("读新文件行: %v", err)
	}
	if strings.Contains(newText, strconv.Itoa(time.Now().Year())+"-") {
		t.Fatalf("当年时间不应带年份: %q", newText)
	}
}
