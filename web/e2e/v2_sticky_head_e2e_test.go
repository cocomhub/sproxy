// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_sticky_head_e2e_test.go —— 长表格滚动时表头吸顶（真实浏览器几何断言）。
//
// 缺陷背景（2026-12-05）：文件/任务/条目表可能有 200+ 行（分页一页），滚到中段就看不到列名，
// 用户得靠猜哪列是大小/时间。`.content` 是纵向滚动容器 ⇒ `thead th { position: sticky; top:0 }`
// 即可吸顶。这里用**页面几何**验证，而不是只看 CSS 里有没有那行 —— sticky 在 overflow/background
// 不满足条件时会静默失效。

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// buildFileListBody 造 count 条文件（目录在前、名字自然排序交给前端）。
func buildFileListBody(count int) string {
	var b strings.Builder
	b.WriteString(`{"files":[`)
	for i := 0; i < count; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"name":"f`)
		b.WriteString(pad3(i))
		b.WriteString(`.mp4","size":1024,"is_dir":false,"mod_time":1700000000}`)
	}
	b.WriteString(`],"total":`)
	b.WriteString(itoa(count))
	b.WriteString(`}`)
	return b.String()
}

// pad3 把整数补足 3 位（避免名字自然排序与创建顺序混淆）。
func pad3(n int) string {
	s := itoa(n)
	for len(s) < 3 {
		s = "0" + s
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf []byte
	for n > 0 {
		buf = append([]byte{byte('0' + n%10)}, buf...)
		n /= 10
	}
	return string(buf)
}

// TestV2_StickyTableHeaderStaysOnTop 锁「滚动后表头仍在内容区顶部」。
func TestV2_StickyTableHeaderStaysOnTop(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := buildFileListBody(80) // 80 行足以滚动
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}

	// 滚动内容区到中段。
	// 注意 Evaluate 的返回值要**显式读回来**（此前写成 `if _, err :=` 丢弃返回值，
	// 后面拿不到 scrollTop 只能靠二次读取，容易与滚动时机错位）。
	if _, err := page.Evaluate(`() => {
		const c = document.querySelector('.content');
		if (!c) { return 0; }
		c.scrollTop = 600;
		return c.scrollTop;
	}`, nil); err != nil {
		t.Fatalf("滚动内容区: %v", err)
	}
	// 几何断言：表头 th 的 top 必须贴住内容区 top（±6px，容忍 1px 边框/取整）。
	raw, err := page.Evaluate(`() => {
		const c = document.querySelector('.content');
		const table = document.querySelector('#v2-file-body') ? document.querySelector('#v2-file-body').closest('table') : null;
		const th = table ? table.querySelector('thead th') : null;
		if (!c || !th) { return null; }
		const cs = getComputedStyle(c);
		return { contentTop: c.getBoundingClientRect().top, thTop: th.getBoundingClientRect().top,
		         padTop: parseFloat(cs.paddingTop) || 0, scrollTop: c.scrollTop };
	}`, nil)
	if err != nil {
		t.Fatalf("读取几何: %v", err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("几何数据 = %v (type %T)", raw, raw)
	}
	// Playwright 的 Evaluate 对整数返回 int、浮点返回 float64 ⇒ 统一按字符串解析（曾只认 float64，
	// 整数值全部读成 -1，导致断言误报「没滚动」）。
	toF := func(k string) float64 {
		v, _ := strconv.ParseFloat(fmt.Sprint(m[k]), 64)
		return v
	}
	scrollTop, contentTop, thTop, padTop := toF("scrollTop"), toF("contentTop"), toF("thTop"), toF("padTop")
	t.Logf("几何: %#v", m)
	if scrollTop < 500 {
		t.Fatalf("内容区没滚动起来（scrollTop=%v），断言无意义", scrollTop)
	}
	// sticky 的 `top:0` 贴在滚动容器的**padding 内侧** ⇒ 期望位置 = contentTop + padding-top。
	want := contentTop + padTop
	if math.Abs(thTop-want) > 6 {
		t.Fatalf("滚动 %vpx 后表头未吸顶：thTop=%.1f，期望 %.1f（contentTop=%.1f padTop=%.1f）—— 列名已滚出视口",
			scrollTop, thTop, want, contentTop, padTop)
	}
}
