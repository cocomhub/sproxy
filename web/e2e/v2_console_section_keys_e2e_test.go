// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_console_section_keys_e2e_test.go —— Alt+←/→ 必须能走到**全部**控制台分区。
//
// 缺陷背景（2026-12-07，人工使用体验 / 键盘）：keyboard.js 里手写了一份 8 项分区表，而实际导航有 13 项
// （多 volumes / cache / mesh / hub / shares）⇒ Alt+←/→ 永远走不到那 5 个分区，键盘用户根本到不了。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConsoleSectionKeysReachAllSections(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/files?*", "**/api/issues**"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"files":[],"items":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/console", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-nav [data-cs]", playwright.WaitForSelectorStateAttached, 8000); err != nil {
		t.Fatalf("分区导航未渲染: %v", err)
	}
	// 逐次按 Alt+→，收集 13 次之内出现的所有 aria-current 分区名。
	cur := func() string {
		v, err := page.Evaluate(`(function(){
			var b = document.querySelector('[data-cs][aria-current="page"]');
			return b ? b.getAttribute('data-cs') : '';})()`)
		if err != nil {
			t.Fatalf("读当前分区: %v", err)
		}
		s, _ := v.(string)
		return s
	}
	seen := map[string]bool{}
	if s := cur(); s != "" {
		seen[s] = true
	}
	// 每次按键后**等到 aria-current 变化**再继续（避免读到上一帧而漏记分区）。
	for i := 0; i < 20; i++ {
		before := cur()
		if err := page.Keyboard().Press("Alt+ArrowRight"); err != nil {
			t.Fatalf("按 Alt+→: %v", err)
		}
		changed := false
		for j := 0; j < 100; j++ {
			if after := cur(); after != before {
				seen[after] = true
				changed = true
				break
			}
		}
		if !changed {
			t.Fatalf("第 %d 次 Alt+→ 后分区没有变化（停在 %q）", i+1, before)
		}
	}
	// 13 个分区都必须能通过键盘到达。
	want := []string{"overview", "tasks", "issues", "audit", "config", "notify", "verify", "access", "volumes", "cache", "mesh", "hub", "shares"}
	var missing []string
	for _, w := range want {
		if !seen[w] {
			missing = append(missing, w)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("Alt+→ 走不到这些分区：%s（已到达：%s）", strings.Join(missing, ","), keysOf(seen))
	}
}

func keysOf(m map[string]bool) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return strings.Join(out, ",")
}
