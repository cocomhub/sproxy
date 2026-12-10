// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_drawer_modality_e2e_test.go —— 抽屉的**模态契约**：滚动锁、aria-modal、焦点归还。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：
//   · 抽屉只有 `role="dialog"`，没有 `aria-modal`（其他模态都有）⇒ 读屏仍会读到背后的页面；
//   · 打开时 body 应锁滚动（贴合模态），关闭后必须解锁 —— 首版把 `aria-modal` 静态写在 HTML 上，
//     focus-trap 的 auto() 在**页面加载时**就把离屏抽屉当可见模态并锁滚动，
//     且 auto() 只观察 `[aria-modal=true]` 的当前集合 ⇒ 关闭时（属性被移除）**永不释放**，
//     body 一直 `overflow:hidden`（实测：整页无法滚动）。
//   · 若同时挂显式 trap + auto trap，关闭时两层 release 互相覆盖恢复目标 ⇒ 焦点落到已隐藏的
//     关闭按钮上（而不是触发它的「详情」按钮）。
//
// 现约定：抽屉开 ⇒ `aria-modal="true"` + 锁滚动 + 焦点进入；关 ⇒ 属性移除 + 解锁 + 焦点归还触发者。
// 抽屉标 `data-focus-trap="manual"`，由 auto() 跳过（单一陷阱来源）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_DrawerModalityLocksScrollAndRestoresFocus(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/files/meta*", "**/api/versions*", "**/api/shares*", "**/api/volumes*", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"meta":{},"versions":[],"shares":[],"volumes":[],"extra":{},"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr button", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("行内按钮未渲染: %v", err)
	}

	// 页面初始不应锁滚动（抽屉在 HTML 里是 aria-hidden 的离屏元素）。
	if ov, _ := page.Evaluate(`() => getComputedStyle(document.body).overflow`, nil); ov == "hidden" {
		t.Fatalf("页面加载后 body 就被锁滚动 —— 离屏抽屉被当成可见模态（auto() 误判）")
	}

	// ① 打开：aria-modal=true、body 锁定、焦点进入抽屉。
	if err := page.Locator("#v2-file-body tr button").First().Click(); err != nil {
		t.Fatalf("打开详情抽屉: %v", err)
	}
	if werr := waitEval(page, `() => {
		const d = document.getElementById('v2-drawer');
		return d.getAttribute('aria-modal') === 'true' &&
			getComputedStyle(document.body).overflow === 'hidden' &&
			d.contains(document.activeElement);
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ modal: document.getElementById('v2-drawer').getAttribute('aria-modal'), ov: getComputedStyle(document.body).overflow })`, nil)
		t.Fatalf("打开抽屉后应 aria-modal=true + 锁滚动 + 焦点在内（实际 %v）: %v", m, werr)
	}

	// ② 关闭：属性移除、解锁滚动、焦点回到触发行按钮。
	if err := page.Locator("#v2-dr-close").Click(); err != nil {
		t.Fatalf("关闭抽屉: %v", err)
	}
	if werr := waitEval(page, `() => {
		const d = document.getElementById('v2-drawer');
		return d.getAttribute('aria-modal') === null &&
			getComputedStyle(document.body).overflow !== 'hidden' &&
			!!(document.activeElement && document.activeElement.closest &&
				document.activeElement.closest('#v2-file-body tr'));
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ modal: document.getElementById('v2-drawer').getAttribute('aria-modal'), ov: getComputedStyle(document.body).overflow, focus: document.activeElement && document.activeElement.tagName })`, nil)
		t.Fatalf("关闭抽屉后应解锁滚动 + 焦点回到行内触发按钮（实际 %v）: %v", m, werr)
	}
}
