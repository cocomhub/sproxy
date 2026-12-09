// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_share_max_validation_e2e_test.go —— 「下载上限」填错必须报错，不能静默变成「不限次数」。
//
// 缺陷背景（2026-12-07，人工使用体验）：此前 `Number(raw) || 0` —— 填 `abc` / `-1` / `1e3`
// 都得到 **0 = 不限下载次数**：用户以为限了 N 次，实际无限（分享发出去后无法收回）。

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/mxschmitt/playwright-go"
)

func TestV2_ShareMaxRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	var posts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	fileBody := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(fileBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/shares*", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			atomic.AddInt32(&posts, 1)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"shares":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route shares: %v", err)
	}
	for _, pat := range []string{"**/api/files/meta*", "**/api/versions*", "**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"meta":{},"versions":[],"shares":[],"volumes":[],"prefs":{},"extra":{},"stored":{}}`),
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
	if err := page.Locator("#v2-file-body tr").First().Locator("button[data-action=detail]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := page.Locator("[data-drtab=share]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("切到分享分区: %v", err)
	}
	if err := waitLoc(page, "#v2-share-max", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("分享表单未显示: %v", err)
	}
	// 非法输入（`-1` 在 number input 里会被浏览器当空；用 `1e3` 与 `1.5` 验证解析拒绝）。
	for _, bad := range []string{"1.5", "1e3", "-3"} {
		if err := page.Locator("#v2-share-max").Fill(bad); err != nil {
			t.Fatalf("填写 %q: %v", bad, err)
		}
		if err := page.Locator("#v2-share-create").Click(
			playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
			t.Fatalf("点创建(%q): %v", bad, err)
		}
		// 校验在 POST 之前返回 ⇒ 结果区出现错误文案。等它出现再断言「没发过请求」，
		// 避免把「请求还没到」误当成「被拦截」（那样的断言在慢机上恒真、失去检出能力）。
		waitTextVisible(t, page, "#v2-share-result", "下载上限", 8000)
		if n := atomic.LoadInt32(&posts); n != 0 {
			t.Fatalf("非法下载上限 %q 不得创建分享（实际 %d 次）", bad, n)
		}
	}
	// 合法：填 3 ⇒ 正常创建（证明校验不是把所有输入都拦掉）。
	if err := page.Locator("#v2-share-max").Fill("3"); err != nil {
		t.Fatalf("填写 3: %v", err)
	}
	if err := page.Locator("#v2-share-create").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点创建(3): %v", err)
	}
	// **有界等待**：点击只保证事件已派发，POST 是异步的（浏览器 → 服务端 → 计数）。
	// 此前立即断言 ⇒ 慢机上偶发「应创建 1 次分享（实际 0 次）」（本会话 2 次命中 CI）。
	testutil.WaitFor(t, testutil.ScaleTimeout(10*time.Second), func() bool {
		return atomic.LoadInt32(&posts) == 1
	}, func() string {
		return fmt.Sprintf("合法下载上限应创建 1 次分享（实际 %d 次）", atomic.LoadInt32(&posts))
	})
}
