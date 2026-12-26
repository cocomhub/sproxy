// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_modal_dialog_e2e_test.go —— 动态模态的「对话框契约」：可访问名 / Esc 关闭 /
// 校验与服务端失败落在框内（2026-12-13 浏览器实测）。
//
// 缺陷：
//  1. `role="dialog"` 缺可访问名 ⇒ 读屏只报「对话框」；
//  2. 「批量重命名」「创建用户卷」没有 Esc 关闭；
//  3. 批量重命名的组合校验只弹 toast（框内无提示、字段无 aria-invalid）；
//  4. 创建用户卷的校验与服务端 400 都写页面级 banner —— 被遮罩挡住，框内一片安静。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/testutil"

	"github.com/mxschmitt/playwright-go"
)

// visibleDialogJS 返回「真正可见」的对话框说明（排除抽屉那类 transform 移出屏幕的伪可见）。
const visibleDialogJS = `() => Array.from(document.querySelectorAll('[role=dialog]')).filter((d) => {
  if (d.hidden || d.getAttribute('aria-hidden') === 'true') { return false; }
  if (d.closest('[inert]')) { return false; }
  const r = d.getBoundingClientRect();
  return r.width > 4 && r.height > 4 && r.right > 0 && r.left < innerWidth;
}).map((d) => {
  const lb = d.getAttribute('aria-labelledby');
  const t = lb ? document.getElementById(lb) : null;
  return { name: t ? (t.textContent || '').trim() : (d.getAttribute('aria-label') || ''),
    labelId: lb, labelResolves: lb ? !!t : null };
})`

func TestV2_MkdirDialogHasAccessibleNameAndEsc(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 给一个具体卷：聚合视图（「全部卷」）会禁用「新建目录」（无确定目标），届时按钮不可点。
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","ok":true}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	if err := page.AddInitScript(playwright.Script{Content: playwright.String(`() => {
		try { localStorage.setItem('sproxy_v2_volume', 'default'); } catch (e) {}
	}`)}); err != nil {
		t.Fatalf("AddInitScript: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if werr := waitEval(page, `() => {
		const v = document.getElementById('v2-volume');
		return !!v && v.options.length > 0 && v.value !== '';
	}`); werr != nil {
		t.Fatalf("文件视图未初始化: %v", werr)
	}
	if err := waitLoc(page, "#v2-mkdir", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("新建目录按钮未渲染: %v", err)
	}
	if err := page.Locator("#v2-mkdir").Click(); err != nil {
		t.Fatalf("点新建目录: %v", err)
	}
	if werr := waitEval(page, `() => {
		const d = Array.from(document.querySelectorAll('[role=dialog]')).filter((x) => {
			if (x.hidden || x.getAttribute('aria-hidden') === 'true') { return false; }
			const r = x.getBoundingClientRect();
			return r.width > 4 && r.height > 4;
		})[0];
		if (!d) { return false; }
		const lb = d.getAttribute('aria-labelledby');
		const t = lb ? document.getElementById(lb) : null;
		return !!t && (t.textContent || '').indexOf('目录') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(visibleDialogJS, nil)
		t.Fatalf("新建目录对话框必须有可访问名（aria-labelledby → 标题）（实际 %v）: %v", m, werr)
	}
	// Esc 关闭。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	if werr := waitEval(page, `() => Array.from(document.querySelectorAll('[role=dialog]')).filter((x) => {
		if (x.hidden || x.getAttribute('aria-hidden') === 'true') { return false; }
		const r = x.getBoundingClientRect();
		return r.width > 4 && r.height > 4;
	}).length === 0`); werr != nil {
		t.Fatalf("Esc 应关闭对话框: %v", werr)
	}
}

func TestV2_BatchRenameValidationStaysInDialog(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			Body: playwright.String(`{"files":[
				{"name":"a.txt","size":1,"checksum":"c1","mod_time":"2026-12-01T00:00:00Z","is_dir":false},
				{"name":"b.txt","size":2,"checksum":"c2","mod_time":"2026-12-01T00:00:00Z","is_dir":false}],
				"total":2,"subdir":"","volume":"default"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","ok":true}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"a.txt\"] .cb", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 勾选两行后打开批量重命名。
	if _, err := page.Evaluate(`() => {
		document.querySelectorAll('#v2-file-body tr[data-name] .cb').forEach((c) => { if (!c.checked) { c.click(); } });
		return true;
	}`, nil); err != nil {
		t.Fatalf("勾选: %v", err)
	}
	if err := page.Locator("#v2-batch-rename").Click(); err != nil {
		t.Fatalf("打开批量重命名: %v", err)
	}
	if err := waitLoc(page, "#v2-br-prefix", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("批量重命名未打开: %v", err)
	}
	// 不填前缀/后缀直接提交 ⇒ 错误必须**在框内**，且字段带 aria-invalid（不是只弹 toast）。
	if _, err := page.Evaluate(`() => {
		const d = document.getElementById('v2-br-prefix').closest('[role=dialog]');
		d.querySelector('[data-br=ok]').click();
		return true;
	}`, nil); err != nil {
		t.Fatalf("提交: %v", err)
	}
	if werr := waitEval(page, `() => {
		const err = document.getElementById('v2-br-err');
		const pre = document.getElementById('v2-br-prefix');
		return !!err && !err.hidden && (err.textContent || '').indexOf('前缀') >= 0 &&
			pre.getAttribute('aria-invalid') === 'true' && document.activeElement === pre;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const e = document.getElementById('v2-br-err');
			const p = document.getElementById('v2-br-prefix');
			return { errHidden: e && e.hidden, errText: e && (e.textContent || '').slice(0, 30),
				invalid: p && p.getAttribute('aria-invalid'),
				focus: document.activeElement && document.activeElement.id }; }`, nil)
		t.Fatalf("批量重命名的组合校验必须落在框内并定位字段（实际 %v）: %v", m, werr)
	}
	// Esc 关闭。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	if werr := waitEval(page, `() => !document.getElementById('v2-br-prefix')`); werr != nil {
		t.Fatalf("Esc 应关闭批量重命名对话框: %v", werr)
	}
}

func TestV2_CreateVolumeServerErrorStaysInDialog(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 建卷表单字段由 /api/backends 驱动；本用例只验证「服务端错误落在框内」，
	// 固定返回空 schema ⇒ 不触发前端必填校验（否则缺 webdav.url 会在前端被拦）。
	if err := page.Route("**/api/backends", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"backends":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route backends: %v", err)
	}
	if err := page.Route("**/api/volumes/user*", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusBadRequest),
				Body:    playwright.String(`{"message":"名称非法"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/system/volumes"); err != nil {
		t.Fatalf("打开卷分区: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-name, [data-cspane=volumes] button", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("卷分区未渲染: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		const b = Array.from(document.querySelectorAll('[data-cspane=volumes] button'))
			.find((x) => (x.textContent || '').indexOf('创建用户卷') >= 0);
		if (b) { b.click(); }
		return !!b;
	}`, nil); err != nil {
		t.Fatalf("打开创建卷: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-name", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("创建卷对话框未打开: %v", err)
	}
	// 名称必填（客户端校验）⇒ 框内错误 + 字段定位。
	if _, err := page.Evaluate(`() => {
		document.querySelector('[data-vc=ok]').click();
		return true;
	}`, nil); err != nil {
		t.Fatalf("提交空名称: %v", err)
	}
	if werr := waitEval(page, `() => {
		const err = document.getElementById('v2-vc-err');
		const n = document.getElementById('v2-vc-name');
		return !!err && !err.hidden && n.getAttribute('aria-invalid') === 'true' && document.activeElement === n;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const e = document.getElementById('v2-vc-err');
			const n = document.getElementById('v2-vc-name');
			return { hidden: e && e.hidden, text: e && (e.textContent || '').slice(0, 20),
				invalid: n && n.getAttribute('aria-invalid') }; }`, nil)
		t.Fatalf("名称必填的错误必须落在框内并定位字段（实际 %v）: %v", m, werr)
	}
	// 服务端 400 ⇒ 也在框内。
	if _, err := page.Evaluate(`() => {
		const n = document.getElementById('v2-vc-name');
		n.value = 'dupvol';
		n.dispatchEvent(new Event('input', { bubbles: true }));
		document.querySelector('[data-vc=ok]').click();
		return true;
	}`, nil); err != nil {
		t.Fatalf("提交重名: %v", err)
	}
	if werr := waitEval(page, `() => {
		const err = document.getElementById('v2-vc-err');
		return !!err && !err.hidden && (err.textContent || '').length > 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const e = document.getElementById('v2-vc-err'); return e && (e.textContent || ''); }`, nil)
		t.Fatalf("服务端 400 的错误必须落在框内（实际 %v）: %v", m, werr)
	}
}

// TestV2_DeleteOnTrashlessVolumeFallsBackWithConfirm 锁定「软删被拒后**显式确认**再硬删」：
// 加密/远端卷没有回收站，页面默认 soft 时删除必然 400；只弹「请改用硬删」用户没有入口。
// 现在必须在**用户确认**后以 soft=false 重试（禁止静默降级 —— 那是不可恢复删除）。
func TestV2_DeleteOnTrashlessVolumeFallsBackWithConfirm(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	var deletes []string
	if err := page.Route("**/delete?*", func(route playwright.Route) {
		u := route.Request().URL()
		deletes = append(deletes, u)
		if strings.Contains(u, "soft=true") {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusBadRequest),
				Body:    playwright.String(`{"message":"外部卷暂不支持回收站删除（soft=true）：请改用硬删（不带 soft=true）"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true,"message":"删除成功","outcome":"deleted"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route delete: %v", err)
	}
	filesBody := `{"files":[{"name":"sealed.bin","size":9,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c1","volume":"vault"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(filesBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user*", "**/api/ui/prefs", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{},"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr button[data-action=delete]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr button[data-action=delete]").First().Click(); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	// 第一次确认（删除文件？）
	if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("删除确认未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认删除: %v", err)
	}
	// 软删被拒 ⇒ 必须出现「该卷不支持回收站」确认（而不是只弹 toast）。
	if werr := waitEval(page, `() => {
		const t = document.getElementById('v2-confirm-title');
		return t && (t.textContent || '').indexOf('不支持回收站') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const t = document.getElementById('v2-confirm-title'); return t && t.textContent; }`, nil)
		t.Fatalf("软删被拒后必须给出「彻底删除」确认（实际 %v）: %v", m, werr)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认彻底删除: %v", err)
	}
	if werr := waitEval(page, `() => true`); werr != nil {
		t.Fatalf("等待: %v", werr)
	}
	testutil.WaitFor(t, e2eWait(), func() bool { return len(deletes) >= 2 }, "应发出两次删除请求（soft=true 被拒 → soft=false 成功），实际 %v", deletes)
	if !strings.Contains(deletes[0], "soft=true") {
		t.Fatalf("首个请求应带 soft=true: %v", deletes)
	}
	if strings.Contains(deletes[1], "soft=true") {
		t.Fatalf("确认后应以 soft=false 重试: %v", deletes)
	}
}
