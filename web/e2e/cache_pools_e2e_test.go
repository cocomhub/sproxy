// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_pools_e2e_test.go —— 「远程卷本地缓存」Web UI 真浏览器 E2E（task 18）。
//
// 断言策略（与 volume_settings_e2e_test.go 同风格）：用 page.Route 拦截缓存 API 与卷详情
// 路由，以受控数据驱动「缓存池」控制台分区与卷详情抽屉的「本地缓存」卡片，避免依赖真实
// cache_pools 装配（默认测试实例没有缓存池）。
//
// 覆盖：
//
//	① 控制台「缓存池」分区：池/盘用量、条目与待补传计数按 GET /api/cache/pools 渲染，刷新重发请求；
//	② 卷详情「本地缓存」卡片：开关/池/生效来源/基线/统计（GET /api/cache/volumes/{name}）；
//	③ 开关保存走 PUT /api/volumes/{name}/settings/cache，载荷**只有** enabled（不新增 PATCH）；
//	④ 清空：普通确认 → 409 pending ⇒ 二次强制确认 → force=true 载荷；普通清空不丢 awaiting_upload。
package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// cacheE2EPoolsBody 是 GET /api/cache/pools 的受控响应（非 admin：root 脱敏为空串）。
const cacheE2EPoolsBody = `{"can_manage":true,"pools":[{"name":"default","used":1024,"capacity":4096,"entries":3,"awaiting_upload":1,
  "hits":3,"misses":1,"ui_owned":false,
  "volumes":["ext"],
  "config":{"default_action":"nocache","watermark":0.75,"reserve_min":0,"max_entry_bytes":0,"max_bytes":0,
    "ttl_verify_seconds":0,"verify_budget":0,"policy_rules":1,"policy_match":["^s/"],"persisted":"ui"},
  "storages":[{"index":0,"root":"","used":1024,"max_bytes":4096,"available":3072,"available_known":true,"unavailable":false}]}]}`

// cacheE2EVolumeStatsBody 是 GET /api/cache/volumes/ext 的受控响应（含 awaiting_upload 原因）。
const cacheE2EVolumeStatsBody = `{"volume":"ext","pool":"default","entries":3,"bytes":3072,
  "states":{"clean":{"entries":2,"bytes":2048},"awaiting_upload":{"entries":1,"bytes":1024},"unverified":{"entries":0,"bytes":0}},
  "awaiting_upload":{"count":1,"bytes":1024,"reasons":{"remote_existed":1}}}`

// cacheE2EDetailBody 是卷详情响应：一个启用缓存的 webdav 卷（settings 含 cache 分区）。
const cacheE2EDetailBody = `{"volume":{"name":"ext","type":"webdav","mode":"","capacity":0,"usage":0,"state":"healthy"},
  "capabilities":["settings"],
  "settings":[{"key":"cache","label":"本地缓存","read_only":false,
    "description":"远程卷内容的本地缓存开关。",
    "fields":[{"key":"enabled","label":"启用本地缓存","type":"bool","required":false}],
    "value":{"enabled":true,"pool":"default","effective_source":"baseline",
      "baseline":{"enabled":true,"pool":"default","persist_private":false,"purge_on_disable":false},
      "version":2}}]}`

// cacheE2EJSONRoute 注册固定 JSON 响应路由。
func cacheE2EJSONRoute(t *testing.T, page playwright.Page, pattern, body string) {
	t.Helper()
	if err := page.Route(pattern, func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route %s: %v", pattern, err)
	}
}

// cacheE2EOpenConsoleSection 进入 v2 控制台并切到指定分区。
func cacheE2EOpenConsoleSection(t *testing.T, page playwright.Page, baseURL, section string) {
	t.Helper()
	// 任务表已迁到传输页（2026-12-09 片 4）：`tasks` 走传输页，其余仍按域进入控制台/系统左栏。
	if section == "tasks" {
		if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
			t.Fatalf("导航(传输): %v", err)
		}
		if err := waitLoc(page, "[data-cspane=tasks]", playwright.WaitForSelectorStateVisible, 15000); err != nil {
			t.Fatalf("传输页任务表未渲染: %v", err)
		}
		return
	}
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=console]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("进入控制台: %v", err)
	}
	if err := consoleSectionClick(page, section); err != nil {
		t.Fatalf("切换到分区 %s: %v", section, err)
	}
}

// TestCachePools_ControlRoomRendersPools 锁定缓存池控制台分区的渲染 + 刷新重拉。
func TestCachePools_ControlRoomRendersPools(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	var poolHits atomic.Int64
	if err := page.Route("**/api/cache/pools", func(route playwright.Route) {
		poolHits.Add(1)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(cacheE2EPoolsBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route pools: %v", err)
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")

	// ① 池行渲染：名称/用量（含百分比）/条目/待补传/盘明细。
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("缓存池行未渲染: %v", err)
	}
	rowText, err := page.Locator("#v2-cp-body").InnerText()
	if err != nil {
		t.Fatalf("读取缓存池行: %v", err)
	}
	// 命中率必须来自池视图的 hits/misses（75.0%）：API 早就给了，UI 曾漏传 ⇒ 恒不显示。
	// 配置回显：持久化来源 + 技术名摘要（用户实测反馈「接口创建的重启后好像没了」⇒
	// UI 必须显式告诉运维「这个池重启后会不会自动恢复」）。
	for _, want := range []string{"default", "1.0 KiB / 4.0 KiB", "25%", "75.0%", "3", "1", "#0",
		"重启自动恢复", "nocache", "1 rule ^s/", "wm 0.75", "被 1 个卷使用：ext"} {
		if !strings.Contains(rowText, want) {
			t.Fatalf("缓存池行缺少 %q: %s", want, rowText)
		}
	}
	if n, _ := page.Locator("#v2-cp-body tr").Count(); n != 1 {
		t.Fatalf("缓存池行数 = %d，want 1", n)
	}

	// ② 全局命中率行（来自 /metrics；默认实例无缓存池 ⇒ 显式「—」而非 0%）。
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-cp-hit'); return t && t.textContent.indexOf('命中率') === 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("命中率行未渲染: %v", err)
	}

	// ③ 刷新按钮重发请求。
	before := poolHits.Load()
	if err := page.Locator("#v2-cp-refresh").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击刷新: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cp-body tr').length === 1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("刷新后池表未保持渲染: %v", err)
	}
	if poolHits.Load() <= before {
		t.Fatalf("刷新未重发 GET /api/cache/pools（hits=%d）", poolHits.Load())
	}
}

// TestCachePools_EmptyState 未配置缓存池时显示显式空态（不渲染伪造行）。
func TestCachePools_EmptyState(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/cache/pools", `{"pools":[]}`)
	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")

	if err := waitLoc(page, "#v2-cp-empty", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("空池未显示空态: %v", err)
	}
	if n, _ := page.Locator("#v2-cp-body tr").Count(); n != 0 {
		t.Fatalf("空池不应渲染行，got %d", n)
	}
	// 未装配缓存池时 /metrics 无 sproxy_remote_cache_* 样本 ⇒ 命中率必须显式「—」，
	// 不得显示 0%（那会被误读为「缓存全未命中」）。
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-cp-hit'); return t && t.textContent.indexOf('命中率 —') === 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		hit, _ := page.Locator("#v2-cp-hit").TextContent()
		t.Fatalf("无样本时命中率文案不符（%v）: %q", err, hit)
	}
}

// cacheE2EOpenVolumeDrawer 进入控制台「卷」分区并打开指定卷详情抽屉。
func cacheE2EOpenVolumeDrawer(t *testing.T, page playwright.Page, baseURL, volume string) {
	t.Helper()
	cacheE2EOpenConsoleSection(t, page, baseURL, "volumes")
	detailBtn := page.Locator(`#v2-vl-body button[data-volume="` + volume + `"]`)
	if err := detailBtn.WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateVisible, Timeout: e2eTimeout(),
	}); err != nil {
		t.Fatalf("等待详情按钮: %v", err)
	}
	if err := detailBtn.First().Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击详情: %v", err)
	}
	if err := waitLoc(page, "#v2-vdrawer.show", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("抽屉未打开: %v", err)
	}
}

// TestCacheVolumeCard_ToggleAndPurge 钉住卷详情「本地缓存」卡片的开关 + 清空闭环。
func TestCacheVolumeCard_ToggleAndPurge(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/volumes", `{"volumes":[{"name":"ext","type":"webdav","mode":"","capacity":0,"usage":0,"state":"healthy"}]}`)
	cacheE2EJSONRoute(t, page, "**/api/volumes/ext/detail**", cacheE2EDetailBody)
	cacheE2EJSONRoute(t, page, "**/api/cache/volumes/ext", cacheE2EVolumeStatsBody)

	var putHits atomic.Int64
	var putBody atomic.Value
	if err := page.Route("**/api/volumes/ext/settings/cache", func(route playwright.Route) {
		putHits.Add(1)
		if p, perr := route.Request().PostData(); perr == nil && p != "" {
			putBody.Store(p)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true,"version":3}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route settings: %v", err)
	}

	var purgeCalls atomic.Int64
	var purgeForce atomic.Value
	var purgeVolume atomic.Value
	if err := page.Route("**/api/cache/purge", func(route playwright.Route) {
		n := purgeCalls.Add(1)
		var req struct {
			Volume string `json:"volume"`
			Force  bool   `json:"force"`
		}
		if p, perr := route.Request().PostData(); perr == nil && p != "" {
			_ = json.Unmarshal([]byte(p), &req)
		}
		purgeForce.Store(req.Force)
		purgeVolume.Store(req.Volume)
		// 第一次（force=false）命中 awaiting_upload → 409 + pending；第二次强制才成功。
		if n == 1 {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusConflict),
				Body: playwright.String(`{"success":false,"pending":1,` +
					`"message":"存在尚未补传远端的 awaiting_upload 条目；确认远端内容正确后使用 force=true 丢弃"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"success":true,"removed":3,"bytes":3072,"pending":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route purge: %v", err)
	}

	cacheE2EOpenVolumeDrawer(t, page, baseURL, "ext")

	// ① 卡片渲染：开关勾选 / 池 / 生效来源 / 统计（条目 + 待补传原因）。
	cb := page.Locator("#v2-vd-cache-enabled")
	if err := cb.WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateVisible, Timeout: e2eTimeout(),
	}); err != nil {
		t.Fatalf("本地缓存开关未渲染: %v", err)
	}
	if checked, cerr := cb.IsChecked(); cerr != nil || !checked {
		t.Fatalf("开关应回显为开启: checked=%v err=%v", checked, cerr)
	}
	src, _ := page.Locator("#v2-vd-cache-source").TextContent()
	if !strings.Contains(src, "default") || !strings.Contains(src, "配置文件基线") {
		t.Fatalf("来源行不符: %q", src)
	}
	if _, err := page.WaitForFunction(
		// 按状态分桶（服务端 states 一直有，此前只展示总数）：clean 2 / awaiting_upload 1。
		"() => { const t = document.querySelector('#v2-vd-cache-stats'); return t && t.textContent.includes('条目 3') && t.textContent.includes('已一致 2') && t.textContent.includes('待补传 1'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		stats, _ := page.Locator("#v2-vd-cache-stats").TextContent()
		t.Fatalf("缓存统计未渲染（%v）: %q", err, stats)
	}

	// ② 关闭开关 → 保存：PUT 载荷只有 enabled（不夹带 version/pool；后端
	//    DisallowUnknownFields 会拒绝多余字段，UI 必须只发这一个键）。
	if err := cb.Uncheck(); err != nil {
		t.Fatalf("取消勾选: %v", err)
	}
	// 用 ExpectRequest 等真实的 PUT 信号（而不是空等待 + 轮询全局计数）。
	if _, err := page.ExpectRequest("**/api/volumes/ext/settings/cache", func() error {
		return page.Locator("#v2-vd-cache-save").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()})
	}, playwright.PageExpectRequestOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("保存开关未触发 PUT settings/cache: %v", err)
	}
	if putHits.Load() != 1 {
		t.Fatalf("应发 1 次 PUT settings/cache，got %d", putHits.Load())
	}
	raw, _ := putBody.Load().(string)
	var sent map[string]any
	if err := json.Unmarshal([]byte(raw), &sent); err != nil {
		t.Fatalf("PUT 载荷非法 JSON: %v (%s)", err, raw)
	}
	if len(sent) != 1 || sent["enabled"] != false {
		t.Fatalf("PUT 载荷应只有 enabled=false，got: %s", raw)
	}

	// ③ 保存成功后重读详情，卡片仍在（等 PUT settle 后重新渲染）。
	if err := waitLoc(page, "#v2-vd-cache-enabled", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("保存后卡片未重新渲染: %v", err)
	}

	// ④ 清空：普通确认 → 409 → 二次强制确认 → force=true。
	if err := page.Locator("#v2-vd-cache-purge").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击清空: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("清空确认框未打开: %v", err)
	}
	firstMsg, _ := page.Locator("#v2-confirm-msg").TextContent()
	if !strings.Contains(firstMsg, "3 条") || !strings.Contains(firstMsg, "1 条尚未补传远端") {
		t.Fatalf("首次确认文案缺统计/警示: %q", firstMsg)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("确认清空: %v", err)
	}
	// 409 后弹出强制确认。
	if _, err := page.WaitForFunction(
		"() => { const m = document.querySelector('#v2-confirm-msg'); return m && m.textContent.includes('强制丢弃'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		msg, _ := page.Locator("#v2-confirm-msg").TextContent()
		t.Fatalf("409 后未弹强制确认（%v）: %q", err, msg)
	}
	if purgeCalls.Load() != 1 {
		t.Fatalf("首次清空应只发 1 次 POST，got %d", purgeCalls.Load())
	}
	if vol, _ := purgeVolume.Load().(string); vol != "ext" {
		t.Fatalf("清空载荷 volume = %q，want ext", vol)
	}
	if forced, _ := purgeForce.Load().(bool); forced {
		t.Fatal("首次清空不得 force（默认要求保留 awaiting_upload）")
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("确认强制丢弃: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('已清空 3 条'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		toasts, _ := page.Locator("#v2-toasts").TextContent()
		t.Fatalf("强制清空后无成功提示（%v）: %q", err, toasts)
	}
	if purgeCalls.Load() != 2 {
		t.Fatalf("强制清空后应共 2 次 POST，got %d", purgeCalls.Load())
	}
	if forced, _ := purgeForce.Load().(bool); !forced {
		t.Fatal("第二次清空载荷应为 force=true")
	}
}

// TestCacheVolumeCard_EscClosesConfirmNotDrawer 锁定抽屉内确认框的 Esc 语义（2026-11-28 修复
// P3-3）：抽屉与确认框都在 **document** 级监听 Esc（同一按键两个监听器都会收到）。用户按
// Esc **取消确认**时，只能关闭确认框，不得连带关掉背后的抽屉。
func TestCacheVolumeCard_EscClosesConfirmNotDrawer(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/volumes", `{"volumes":[{"name":"ext","type":"webdav","mode":"","capacity":0,"usage":0,"state":"healthy"}]}`)
	cacheE2EJSONRoute(t, page, "**/api/volumes/ext/detail**", cacheE2EDetailBody)
	cacheE2EJSONRoute(t, page, "**/api/cache/volumes/ext", cacheE2EVolumeStatsBody)
	// Esc 取消 ⇒ 不得发 POST；仍注册路由以在误发时给出可诊断的失败信号。
	var purgeCalls atomic.Int64
	if err := page.Route("**/api/cache/purge", func(route playwright.Route) {
		purgeCalls.Add(1)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"success":true,"removed":0,"bytes":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route purge: %v", err)
	}

	cacheE2EOpenVolumeDrawer(t, page, baseURL, "ext")
	if err := waitLoc(page, "#v2-vd-cache-purge", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("清空按钮未渲染: %v", err)
	}
	if err := page.Locator("#v2-vd-cache-purge").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击清空: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("清空确认框未打开: %v", err)
	}

	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	// 确认框必须关闭。
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateHidden, 5000); err != nil {
		t.Fatalf("Esc 后确认框必须关闭: %v", err)
	}
	// 抽屉必须仍打开（Esc 被确认框消费，不得穿透到抽屉的 document 级监听）。
	if err := waitLoc(page, "#v2-vdrawer.show", playwright.WaitForSelectorStateVisible, 2000); err != nil {
		t.Fatalf("Esc 取消确认时不得连带关闭抽屉: %v", err)
	}
	if purgeCalls.Load() != 0 {
		t.Fatalf("Esc 取消后不得发出清空请求，got %d", purgeCalls.Load())
	}
}

// TestCacheVolumeCard_EscAfterEarlierConfirmKeepsDrawer 锁定 Esc 守卫的**逆注册序**路径
// （2026-11-28 复审 Important）：`confirm.js` 的 document 级 keydown 在**首次使用任何确认框**
// 时才懒注册，而抽屉的监听器在进「卷」分区时注册。用户若先在控制台用过确认框，则确认框的
// 监听器**先**注册 ⇒ Esc 先被它 `preventDefault` + 关闭。此时「确认框是否仍打开」已为 false，
// 只靠 `isOpen()` 守卫会把 Esc 继续传给抽屉（连带关闭）；必须另有 `defaultPrevented` 守卫。
func TestCacheVolumeCard_EscAfterEarlierConfirmKeepsDrawer(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/volumes", `{"volumes":[{"name":"ext","type":"webdav","mode":"","capacity":0,"usage":0,"state":"healthy"}]}`)
	cacheE2EJSONRoute(t, page, "**/api/volumes/ext/detail**", cacheE2EDetailBody)
	cacheE2EJSONRoute(t, page, "**/api/cache/volumes/ext", cacheE2EVolumeStatsBody)
	var purgeCalls atomic.Int64
	if err := page.Route("**/api/cache/purge", func(route playwright.Route) {
		purgeCalls.Add(1)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"success":true,"removed":0,"bytes":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route purge: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}

	// ① 先「用过一次确认框」：直接调 v2confirm（不 await，promise 挂到 window 上）⇒ 触发
	//    confirm.js 的懒 build，其 document keydown 监听器**此刻注册**（早于抽屉的监听器）。
	if _, err := page.Evaluate(`() => { window.__earlierConfirm = window.v2confirm({ title: '占位', message: '占位' }); }`, nil); err != nil {
		t.Fatalf("触发一次 v2confirm: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("前置确认框未打开: %v", err)
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("关闭前置确认框: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateHidden, 5000); err != nil {
		t.Fatalf("前置确认框未被 Esc 关闭: %v", err)
	}

	// ② **不重新导航**（Goto 会刷新页面、丢掉确认框监听器，退化成顺序路径）：点导航 +
	//    分区按钮进「卷」分区 ⇒ 抽屉 init 在此刻才注册监听器（晚于确认框）。
	if err := page.Locator(".nav[data-route=console]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("进入控制台: %v", err)
	}
	if err := consoleSectionClick(page, "volumes"); err != nil {
		t.Fatalf("切换到卷分区: %v", err)
	}
	detailBtn := page.Locator(`#v2-vl-body button[data-volume="ext"]`)
	if err := detailBtn.WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateVisible, Timeout: e2eTimeout(),
	}); err != nil {
		t.Fatalf("等待详情按钮: %v", err)
	}
	if err := detailBtn.First().Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击详情: %v", err)
	}
	if err := waitLoc(page, "#v2-vdrawer.show", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("抽屉未打开: %v", err)
	}
	if err := waitLoc(page, "#v2-vd-cache-purge", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("清空按钮未渲染: %v", err)
	}
	if err := page.Locator("#v2-vd-cache-purge").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击清空: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("清空确认框未打开: %v", err)
	}

	// ③ Esc：确认框先处理（preventDefault + 关闭）⇒ 抽屉必须看到 defaultPrevented 而放弃关闭。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateHidden, 5000); err != nil {
		t.Fatalf("Esc 后确认框必须关闭: %v", err)
	}
	if err := waitLoc(page, "#v2-vdrawer.show", playwright.WaitForSelectorStateVisible, 2000); err != nil {
		t.Fatalf("确认框先注册时，Esc 取消确认不得连带关闭抽屉: %v", err)
	}
	if purgeCalls.Load() != 0 {
		t.Fatalf("Esc 取消后不得发出清空请求，got %d", purgeCalls.Load())
	}
}

// TestCachePurge_NonLocalOnly409ShowsMessage 锁定 409 的**多义**处理：重建中 / 池关闭的
// 409 没有 pending，**不得**弹「强制丢弃 N 条」确认（那会误导且 force=true 仍被拒），
// 必须显示后端 message 并结束请求。
func TestCachePurge_NonLocalOnly409ShowsMessage(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/volumes", `{"volumes":[{"name":"ext","type":"webdav","mode":"","capacity":0,"usage":0,"state":"healthy"}]}`)
	cacheE2EJSONRoute(t, page, "**/api/volumes/ext/detail**", cacheE2EDetailBody)
	cacheE2EJSONRoute(t, page, "**/api/cache/volumes/ext", cacheE2EVolumeStatsBody)

	var purgeCalls atomic.Int64
	if err := page.Route("**/api/cache/purge", func(route playwright.Route) {
		purgeCalls.Add(1)
		// 后端 ErrRebuilding：409 但**无** pending 字段（与 awaiting_upload 的 409 同状态码不同语义）。
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusConflict),
			Body:    playwright.String(`{"success":false,"message":"清空缓存失败（池正在重建）"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route purge: %v", err)
	}

	cacheE2EOpenVolumeDrawer(t, page, baseURL, "ext")
	if err := waitLoc(page, "#v2-vd-cache-purge", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("清空按钮未渲染: %v", err)
	}

	// 普通确认 → 409（无 pending）⇒ 只显示 message，不再弹强制确认。
	if err := page.Locator("#v2-vd-cache-purge").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击清空: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("首次确认框未打开: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("确认清空: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-vd-cache-state'); return b && !b.hidden && b.textContent.includes('池正在重建'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		msg, _ := page.Locator("#v2-vd-cache-state").TextContent()
		t.Fatalf("非 awaiting_upload 的 409 应显示后端 message（%v）: %q", err, msg)
	}
	if purgeCalls.Load() != 1 {
		t.Fatalf("非 awaiting_upload 409 后不应再发 POST（共 %d 次）", purgeCalls.Load())
	}
	// 不得弹出强制确认（#v2-confirm 应保持隐藏）。
	if open, _ := page.Locator("#v2-confirm").IsVisible(); open {
		msg, _ := page.Locator("#v2-confirm-msg").TextContent()
		t.Fatalf("非 awaiting_upload 的 409 不得弹强制确认框: %q", msg)
	}
	// 按钮释放，可再次操作（防连点禁用不应永久卡住）。
	enabled, _ := page.Locator("#v2-vd-cache-purge").IsEnabled()
	if !enabled {
		t.Fatal("请求结束后清空按钮应恢复可用")
	}
}
