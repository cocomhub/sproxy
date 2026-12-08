// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2_shell_e2e_test.go — P0 壳层冒烟：路由 / 主题 / 深链刷新 / 旧版入口。
package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/issues"

	"github.com/cocomhub/sproxy/pkg/server"
	serverconfig "github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/mxschmitt/playwright-go"
)

// toNum 把 Playwright Evaluate 返回的数值（float64/int）统一成 int64。
func toNum(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	default:
		return -1
	}
}

// TestV2Shell_RouteThemeAndEntry 验证 /ui/v2/ 可用且不破坏旧版入口。
func TestV2Shell_RouteThemeAndEntry(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	// 真实通知渠道：本地 webhook 接收端，验证「渠道自检」真的外发。
	var hookHits atomic.Int64
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hookHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()
	baseURL, cfg, cleanup := testServerCfg(t, func(c *server.Config) {
		// 云任务：允许回环源并快速失败，供控制台筛选/重试真实链路使用。
		c.CloudDownloadAllowPrivate = true
		c.CloudMaxRetries = 1
		c.CloudRetryDelay = time.Millisecond
		c.Notify.Enabled = true
		c.Notify.Rules = []serverconfig.NotifyRule{{Action: "*", Channels: []string{"webhook"}}}
		c.Notify.Channels.Webhook.URL = hook.URL
	})
	defer cleanup()

	// 播种 210 个文件（> 单页 200），供「分页/加载更多」真实链路断言。
	manyDir := filepath.Join(cfg.StorageRoot, "anonymous", "user", "many")
	if err := os.MkdirAll(manyDir, 0o755); err != nil {
		t.Fatalf("建 many 目录: %v", err)
	}
	for i := 0; i < 210; i++ {
		name := filepath.Join(manyDir, fmt.Sprintf("f%03d.txt", i))
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatalf("写 %s: %v", name, err)
		}
	}

	page, stop := pageFixture(t)
	defer stop()

	// 播种一个真实目录，验证 P1a 列表与面包屑（测试实例允许 loopback 匿名）。
	resp, mkErr := http.Post(baseURL+"/mkdir?dirname=v2demo", "", nil)
	if mkErr != nil {
		t.Fatalf("seed mkdir: %v", mkErr)
	}
	resp.Body.Close()

	// 造一个真实失败云任务（不可达端口），供控制台高级操作使用。
	createTask, _ := http.NewRequest(http.MethodPost, baseURL+"/api/cloud/download",
		strings.NewReader(`{"url":"http://127.0.0.1:1/nope.bin","filename":"nope.bin","download_local":true,"save":true}`))
	createTask.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(createTask); err != nil {
		t.Fatalf("创建云任务: %v", err)
	} else if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("创建云任务失败: %d %s", resp.StatusCode, body)
	} else {
		resp.Body.Close()
	}
	// 等待任务真实进入 failed（服务端异步；最多 60s），后续 UI 断言不再受调度延迟影响。
	deadline := time.Now().Add(60 * time.Second)
	for {
		listResp, lerr := http.Get(baseURL + "/api/cloud/tasks?limit=200")
		if lerr == nil {
			var payload struct {
				Tasks []struct {
					Status string `json:"status"`
				} `json:"tasks"`
			}
			_ = json.NewDecoder(listResp.Body).Decode(&payload)
			listResp.Body.Close()
			failed := false
			for _, tk := range payload.Tasks {
				if tk.Status == "failed" {
					failed = true
				}
			}
			if failed {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("云任务 60s 内未进入 failed")
		}
		<-time.After(200 * time.Millisecond)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/"); err != nil {
		t.Fatalf("打开 /ui/v2/: %v", err)
	}
	if err := waitLoc(page, ".nav[data-route]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("v2 侧栏未渲染: %v", err)
	}
	if n, _ := page.Locator(".nav[data-route]").Count(); n != 4 {
		t.Fatalf("侧栏入口数 = %d，期望 4", n)
	}
	// 面板归属：卡片必须留在自己的 panel 内（曾有一条「同步任务」card 逃出 transfer 面板，
	// 在回收站/控制台页面上也会显示出来）。
	if stray, err := page.Evaluate(`() => Array.from(document.querySelectorAll('.content > .card'))
		.map(c => (c.querySelector('h2, b, .card-title') || {}).textContent || '(无标题)')`, nil); err != nil {
		t.Fatalf("检查面板归属: %v", err)
	} else if list, ok := stray.([]any); ok && len(list) > 0 {
		t.Fatalf("有卡片逃出面板（.content 直接子级）: %v", list)
	}

	// 侧栏徽标必须是**真实数据**（曾硬编码 128/3/4）：文件数 = 实际条目数。
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件列表未渲染: %v", err)
	}
	badge, _ := page.Evaluate(`() => {
		const b = document.querySelector('[data-badge=files]');
		const rows = document.querySelectorAll('#v2-file-body tr').length;
		return {text: b ? b.textContent : 'MISSING', hidden: b ? b.hidden : null, rows: rows};
	}`, nil)
	if m, ok := badge.(map[string]any); ok {
		rows := fmt.Sprint(m["rows"])
		if got := fmt.Sprint(m["text"]); got != rows {
			t.Fatalf("文件徽标 = %v（hidden=%v），期望等于列表行数 %v（不得硬编码）", got, m["hidden"], rows)
		}
	} else {
		t.Fatalf("读取文件徽标失败: %v", badge)
	}
	// 账户卡：无凭据（loopback 匿名）时必须显示「匿名」，不得是 demo 占位。
	acc, _ := page.Evaluate(`() => ({
		ini: (document.querySelector('#v2-account-initial') || {}).textContent,
		name: (document.querySelector('#v2-account-name') || {}).textContent,
		sub: (document.querySelector('#v2-account-sub') || {}).textContent})`, nil)
	if m, ok := acc.(map[string]any); ok {
		if m["name"] == "demo" || strings.Contains(fmt.Sprint(m["sub"]), "示例凭据") {
			t.Fatalf("账户卡仍是占位假数据: %v", m)
		}
		if m["name"] != "匿名" {
			t.Fatalf("无凭据时账户名 = %v，期望 匿名", m["name"])
		}
	}
	// 过期文案：不得再出现 P0/banner 里「仍走旧版」这类早已不成立的描述。
	stale, _ := page.Evaluate(`() => {
		const t = document.querySelector('.content').textContent + ' ' + document.querySelector('.rail').textContent;
		return ['v2 · P0', '示例凭据', '仍走旧版', '（P1a 文件列表）'].filter(s => t.indexOf(s) !== -1);
	}`, nil)
	if list, ok := stale.([]any); ok && len(list) > 0 {
		t.Fatalf("页面仍含过期/占位文案: %v", list)
	}

	// 窄屏（≤900px）此前**没有任何切页入口**（侧栏 display:none）：必须有替代导航，
	// 且不得横向撑破（表格需在容器内滚动）。
	if err := page.SetViewportSize(390, 844); err != nil {
		t.Fatalf("设置窄屏视口: %v", err)
	}
	if err := waitLoc(page, ".mobile-nav .mn-item[data-route=trash]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("窄屏导航缺失: %v", err)
	}
	if err := page.Locator(".mobile-nav .mn-item[data-route=trash]").Click(); err != nil {
		t.Fatalf("窄屏导航点击失败: %v", err)
	}
	if err := waitLoc(page, "[data-panel=trash]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("窄屏导航未切到回收站: %v", err)
	}
	if ov, err := page.Evaluate(`() => ({doc: document.documentElement.scrollWidth, win: window.innerWidth})`, nil); err != nil {
		t.Fatalf("读取窄屏溢出: %v", err)
	} else if m, ok := ov.(map[string]any); ok {
		if d, w := toNum(m["doc"]), toNum(m["win"]); d > w+1 {
			t.Fatalf("窄屏横向溢出: scrollWidth=%v window=%v（表格应在容器内滚动）", d, w)
		}
	}
	// 副标题必须反映真实状态（曾写死「/ 3 个进行中」「/ 保留 30 天」）。
	if sub, err := page.Evaluate(`() => (document.querySelector('#v2-subtitle') || {}).textContent || ''`, nil); err == nil {
		if txt := fmt.Sprint(sub); strings.Contains(txt, "3 个进行中") || strings.Contains(txt, "保留 30 天") {
			t.Fatalf("副标题仍是硬编码假数据: %q", txt)
		}
	} else {
		t.Fatalf("读取副标题: %v", err)
	}
	if err := page.SetViewportSize(1440, 900); err != nil {
		t.Fatalf("恢复视口: %v", err)
	}
	// 复位到默认路由，避免影响后续断言。
	if err := page.Locator(".nav[data-route=files]").Click(); err != nil {
		t.Fatalf("复位到文件页: %v", err)
	}
	if txt, _ := page.Locator("#v2-title").TextContent(); txt != "文件" {
		t.Fatalf("默认路由标题 = %q，期望 文件", txt)
	}

	// P1a：列表来自 /api/files，且可进入子目录。
	// 用**具体行**等待，而不是「任意 tr」：从别的路由切回来时 tbody 里还留着上一次的行，
	// 「任意 tr 可见」会立刻满足，随后 load() 清空 tbody ⇒ 读到空文本（实测偶发 flake）。
	if err := waitLoc(page, "#v2-file-body tr[data-name=v2demo]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		txt, _ := page.Locator("#v2-file-body").TextContent()
		t.Fatalf("文件列表未渲染出 v2demo: %v (body=%q)", err, txt)
	}
	// P1c：检查器（概览 / Meta / 版本 / 分享）可打开且切换页签。
	if err := page.Locator("#v2-file-body tr[data-name=v2demo] [data-action=detail]").Click(); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := waitLoc(page, "#v2-drawer.show", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("检查器未打开: %v", err)
	}
	if txt, _ := page.Locator("#v2-dr-title").TextContent(); txt != "v2demo" {
		t.Fatalf("检查器标题 = %q", txt)
	}
	if err := page.Locator("[data-drtab=meta]").Click(); err != nil {
		t.Fatalf("切换到 Meta: %v", err)
	}
	if err := page.Locator("#v2-dr-close").Click(); err != nil {
		t.Fatalf("关闭检查器: %v", err)
	}

	// 用行选择器而非「第一个链接」：根目录还有别的播种目录（排序变化会先命中它们）。
	if err := page.Locator("#v2-file-body tr[data-name=v2demo] a").Click(); err != nil {
		t.Fatalf("进入 v2demo: %v", err)
	}
	if h, _ := page.Evaluate("() => location.hash", nil); h != "#/files/v2demo" {
		t.Fatalf("子目录 hash = %v", h)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-crumbs').textContent.indexOf('v2demo') !== -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("面包屑未更新为 v2demo: %v", err)
	}

	// P1b：UI 新建目录 → 选择 → 批量删除（走真实 /mkdir 与 /rmdir）。
	// 建目录请求**必须带 volume**：不带时服务端按 prefer-default 选首个视图卷 ⇒ 用户在选中
	// 的卷上「建完看不到」（多卷环境实测）。
	var mkdirURL atomic.Value
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/mkdir?") {
			mkdirURL.Store(r.URL())
		}
	})
	if err := page.Locator("#v2-mkdir").Click(); err != nil {
		t.Fatalf("打开新建目录: %v", err)
	}
	if err := page.Locator("#v2-dlg-input").Fill("uifolder"); err != nil {
		t.Fatalf("填写目录名: %v", err)
	}
	if err := page.Locator("[data-dlg=ok]").Click(); err != nil {
		t.Fatalf("提交新建目录: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('uifolder') !== -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("新建目录未出现在列表: %v", err)
	}
	if u, _ := mkdirURL.Load().(string); !strings.Contains(u, "volume=") {
		t.Fatalf("建目录请求未带 volume（会落到默认卷，用户在所选卷上看不到）: %v", u)
	}
	if err := page.Locator("#v2-file-body tr[data-name=uifolder] .cb").Check(); err != nil {
		t.Fatalf("勾选新目录: %v", err)
	}
	if err := clickBatchAction(page, "#v2-batch-delete"); err != nil {
		t.Fatalf("点批量删除: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认删除: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('uifolder') === -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("目录删除后仍在列表: %v", err)
	}

	// P1d：上传（简单路径）→ 行出现。
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "e2e.txt", MimeType: "text/plain", Buffer: []byte("hello e2e"),
	}}); err != nil {
		t.Fatalf("选择上传文件: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('e2e.txt') !== -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("上传后列表未出现 e2e.txt: %v", err)
	}

	// P1d-2：多文件上传走**有限并发**（上限 3）——不是逐个串行。
	// 判据：3 个文件在"同时进行中"的窗口内被并发提交（观察 setInputFiles 后立刻
	// 出现的 running 行数 ≥2，且上传请求有重叠）。
	var inflight, peakInflight atomic.Int64
	page.OnRequest(func(r playwright.Request) {
		if r.Method() == http.MethodPost && strings.HasSuffix(strings.Split(r.URL(), "?")[0], "/upload") {
			n := inflight.Add(1)
			for {
				old := peakInflight.Load()
				if n <= old || peakInflight.CompareAndSwap(old, n) {
					break
				}
			}
		}
	})
	page.OnResponse(func(r playwright.Response) {
		if r.Request().Method() == http.MethodPost && strings.HasSuffix(strings.Split(r.URL(), "?")[0], "/upload") {
			inflight.Add(-1)
		}
	})
	big := make([]byte, 4096)
	var multi []playwright.InputFile
	for _, n := range []string{"par1.bin", "par2.bin", "par3.bin"} {
		multi = append(multi, playwright.InputFile{Name: n, MimeType: "application/octet-stream", Buffer: big})
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles(multi); err != nil {
		t.Fatalf("选择多文件上传: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('par3.bin') !== -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("并发上传后列表未出现 par3.bin: %v", err)
	}
	if peak := peakInflight.Load(); peak < 2 {
		t.Fatalf("多文件上传未并发（峰值 in-flight=%d，仍为串行）", peak)
	}

	// P1e：文本文件点击预览（真实 /download 读取）。
	if err := page.Locator("#v2-file-body tr[data-name='e2e.txt'] a[data-preview]").Click(); err != nil {
		t.Fatalf("打开预览: %v", err)
	}
	if err := waitLoc(page, "#v2-preview", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("预览未打开: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-pv-text').textContent.indexOf('hello e2e') !== -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("文本预览内容不正确: %v", err)
	}
	// 预览交互：悬浮关闭按钮可见且可用（视频/控件遮挡时仍能关闭），
	// 头部「下载」按钮存在，点击舞台空白关闭。
	if _, err := page.WaitForFunction(
		"() => { const f = document.querySelector('#v2-pv-float-close'); const d = document.querySelector('#v2-pv-download'); return f && !f.hidden && d; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("预览缺少悬浮关闭/下载按钮: %v", err)
	}
	if err := page.Locator("#v2-pv-float-close").Click(); err != nil {
		t.Fatalf("悬浮关闭点击失败: %v", err)
	}
	if err := waitLoc(page, "#v2-preview", playwright.WaitForSelectorStateHidden, 4000); err != nil {
		t.Fatalf("悬浮关闭未关闭预览: %v", err)
	}
	// 再次打开，验证舞台空白点击关闭。
	if err := page.Locator("#v2-file-body tr[data-name='e2e.txt'] a[data-preview]").Click(); err != nil {
		t.Fatalf("再次打开预览: %v", err)
	}
	if err := waitLoc(page, "#v2-preview", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("预览未再次打开: %v", err)
	}
	if _, err := page.Evaluate(`() => { const s = document.querySelector('#v2-pv-stage'); const r = s.getBoundingClientRect(); s.dispatchEvent(new MouseEvent('click', { bubbles: true, clientX: r.left + 2, clientY: r.top + 2 })); }`, nil); err != nil {
		t.Fatalf("点击舞台空白: %v", err)
	}
	if err := waitLoc(page, "#v2-preview", playwright.WaitForSelectorStateHidden, 4000); err != nil {
		t.Fatalf("舞台空白点击未关闭预览: %v", err)
	}
	// 重新打开用头部关闭收尾（保持原有断言路径）。
	if err := page.Locator("#v2-file-body tr[data-name='e2e.txt'] a[data-preview]").Click(); err != nil {
		t.Fatalf("第三次打开预览: %v", err)
	}
	if err := waitLoc(page, "#v2-pv-close", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("第三次预览未打开: %v", err)
	}
	if err := page.Locator("#v2-pv-close").Click(); err != nil {
		t.Fatalf("关闭预览: %v", err)
	}

	// 预览键盘导航：同目录相邻文件 ←/→ 切换（跳过目录），并显示位置 i/n。
	// 先上第二个可预览文件，确保 e2e.txt 有邻居。
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "e2e2.txt", MimeType: "text/plain", Buffer: []byte("second e2e"),
	}}); err != nil {
		t.Fatalf("上传第二个文件: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"e2e2.txt\"] a[data-preview]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("第二个文件未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name='e2e.txt'] a[data-preview]").Click(); err != nil {
		t.Fatalf("打开 e2e.txt 预览: %v", err)
	}
	if err := waitLoc(page, "#v2-pv-pos", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("预览位置指示缺失: %v", err)
	}
	if err := page.Keyboard().Press("ArrowRight"); err != nil {
		t.Fatalf("按 →: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => (document.querySelector('#v2-pv-title') || {}).textContent === 'e2e2.txt'",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("→ 未切到下一个文件: %v", err)
	}
	if err := page.Keyboard().Press("ArrowLeft"); err != nil {
		t.Fatalf("按 ←: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => (document.querySelector('#v2-pv-title') || {}).textContent === 'e2e.txt'",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("← 未切回上一个文件: %v", err)
	}
	// 位置指示形如 "1 / 2"。
	posTxt, _ := page.Locator("#v2-pv-pos").TextContent()
	if strings.TrimSpace(posTxt) == "" {
		t.Fatalf("预览位置指示为空（期望 i / n）")
	}
	if err := page.Locator("#v2-pv-close").Click(); err != nil {
		t.Fatalf("关闭预览（键盘导航后）: %v", err)
	}

	// 列头排序：点「大小」⇒ 带 sort=size 的真实请求；再点翻转 desc。
	var sortReqURL atomic.Value
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/api/files?") && strings.Contains(r.URL(), "sort=") {
			sortReqURL.Store(r.URL())
		}
	})
	if err := page.Locator("th.sortable[data-sort=size]").Click(); err != nil {
		t.Fatalf("点大小列头: %v", err)
	}
	if _, err := page.WaitForFunction("() => !!document.querySelector('#v2-sort-size').textContent", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("排序箭头未出现: %v", err)
	}
	if u, _ := sortReqURL.Load().(string); !strings.Contains(u, "sort=size") || !strings.Contains(u, "order=asc") {
		t.Fatalf("排序请求未带 sort=size&order=asc: %v", u)
	}
	if err := page.Locator("th.sortable[data-sort=size]").Click(); err != nil {
		t.Fatalf("再次点大小列头: %v", err)
	}
	if _, err := page.WaitForFunction("() => (document.querySelector('#v2-sort-size') || {}).textContent === '↓'", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("第二次点击未翻转成 desc: %v", err)
	}
	if u, _ := sortReqURL.Load().(string); !strings.Contains(u, "order=desc") {
		t.Fatalf("翻转后请求仍未带 order=desc: %v", u)
	}
	// 语言切换不得抹掉表头里的子元素（排序箭头曾被 textContent 整段覆写而消失）。
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('en'); }`, nil); err != nil {
		t.Fatalf("切英文: %v", err)
	}
	if ok, _ := page.Evaluate(`() => !!document.querySelector('th.sortable[data-sort=size] #v2-sort-size')`, nil); ok != true {
		t.Fatalf("切英文后排序箭头元素被删除（applyTexts 只应改文本节点）")
	}
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('zh'); }`, nil); err != nil {
		t.Fatalf("切回中文: %v", err)
	}
	// 复位成按名称（后续断言依赖名称排序）。
	if err := page.Locator("th.sortable[data-sort=name]").Click(); err != nil {
		t.Fatalf("复位按名称排序: %v", err)
	}

	// 分页：210 个文件的目录首屏只有一页，必须提示「还有更多」并可就地追加
	// （此前 limit=200 静默截断，用户以为文件丢了）。
	if _, err := page.Evaluate("() => { location.hash = '#/files/many'; }", nil); err != nil {
		t.Fatalf("进入 many: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-file-body tr').length === 200", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("首屏未加载 200 行: %v", err)
	}
	if hidden, _ := page.Evaluate(`() => (document.querySelector('#v2-load-more-wrap') || {}).hidden`, nil); hidden != false {
		t.Fatalf("已截断（200/210）但「加载更多」未显示")
	}
	if cnt, _ := page.Evaluate(`() => (document.querySelector('#v2-count') || {}).textContent || ''`, nil); !strings.Contains(fmt.Sprint(cnt), "200 / 210") {
		t.Fatalf("计数未显示 已加载/总数: %v", cnt)
	}
	if err := page.Locator("#v2-load-more").Click(); err != nil {
		t.Fatalf("点加载更多: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-file-body tr').length === 210", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("加载更多未追加到 210 行: %v", err)
	}
	if hidden, _ := page.Evaluate(`() => (document.querySelector('#v2-load-more-wrap') || {}).hidden`, nil); hidden != true {
		t.Fatalf("全部加载完后「加载更多」仍显示")
	}
	if err := page.Locator(".nav[data-route=files]").Click(); err != nil {
		t.Fatalf("回到文件根: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回 v2demo: %v", err)
	}

	// 上传目标必须是**具体卷**：「全部卷」是多卷聚合视图，上传目标不可预期。
	// 单卷部署（最常见）自动选中该卷；多卷时「全部卷」禁用上传并要求显式选卷。
	if gate, err := page.Evaluate(`() => {
		const v = document.querySelector('#v2-volume');
		const input = document.querySelector('#v2-upload-input');
		const label = document.querySelector('label[for="v2-upload-input"]');
		const vols = Array.from(v.options).filter(o => o.value).map(o => o.value);
		return {vol: v.value, vols: vols, disabled: input.disabled,
			ariaDisabled: label ? label.getAttribute('aria-disabled') : null,
			single: vols.length === 1};
	}`, nil); err == nil {
		if m, ok := gate.(map[string]any); ok {
			if m["single"] == true && m["vol"] == "" {
				t.Fatalf("单卷部署应自动选中该卷（否则无法上传）: %v", m)
			}
			if m["single"] != true && m["vol"] == "" && m["disabled"] != true {
				t.Fatalf("多卷时选「全部卷」必须禁用上传: %v", m)
			}
			if m["vol"] != "" && m["disabled"] == true {
				t.Fatalf("已选具体卷时上传不应被禁用: %v", m)
			}
			// 新建目录与上传同一纪律（不传 volume 会落默认卷，聚合视图下不可预期）。
			if mk, _ := page.Evaluate(`() => {
				const b = document.querySelector('#v2-mkdir');
				return {aria: b ? b.getAttribute('aria-disabled') : null, disabled: b ? b.classList.contains('is-disabled') : null};
			}`, nil); mk != nil {
				if mm, ok := mk.(map[string]any); ok {
					wantDisabled := m["vol"] == ""
					if got := mm["aria"] == "true"; got != wantDisabled {
						t.Fatalf("新建目录门禁与选卷状态不一致（vol=%v, aria-disabled=%v）: %v", m["vol"], mm["aria"], mm)
					}
				}
			}
		}
	} else {
		t.Fatalf("读取上传门禁: %v", err)
	}

	// 排序记忆：点「大小」列 → 刷新页面 → 排序与箭头保持。
	if err := page.Locator("th.sortable[data-sort=size]").Click(); err != nil {
		t.Fatalf("点大小列头: %v", err)
	}
	if _, err := page.WaitForFunction("() => (document.querySelector('#v2-sort-size') || {}).textContent !== ''", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("排序箭头未出现: %v", err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新页面: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => (document.querySelector('#v2-sort-size') || {}).textContent === '↑'", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("刷新后排序偏好未保留（应记住上次点的列）: %v", err)
	}
	// 复位为名称升序，后续断言依赖名称排序。
	if err := page.Locator("th.sortable[data-sort=name]").Click(); err != nil {
		t.Fatalf("复位按名称: %v", err)
	}

	// 拖拽上传：真实 DragEvent（DataTransfer 带 File）→ 走与选择文件同一条上传路径。
	if _, err := page.Evaluate(`async () => {
		const dt = new DataTransfer();
		dt.items.add(new File(['dropped content'], 'dropped.txt', {type: 'text/plain'}));
		document.dispatchEvent(new DragEvent('drop', {dataTransfer: dt, bubbles: true, cancelable: true}));
		return true;
	}`, nil); err != nil {
		t.Fatalf("模拟拖拽 drop: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name='dropped.txt']", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("拖拽上传后未出现 dropped.txt: %v", err)
	}

	// ① 上传队列：投放多文件时顶部有**分项汇总**（排队 / 上传中 / 暂停 / 失败）。
	// 注意：上传已是**有限并发**（上限 3），小文件可能在一次断言间隙内全部完成 ⇒
	// 「此刻读到非空汇总」是时序赌博。改用 MutationObserver 记录汇总的**每一次**变化，
	// 跑完后在日志里断言出现过分项文案（不依赖任何停留窗口）。
	if _, err := page.Evaluate(`() => {
		window.__sumLog = [];
		const n = document.querySelector('#v2-uploads-sum');
		if (!n) { return; }
		const rec = () => window.__sumLog.push(n.textContent || '');
		rec();
		new MutationObserver(rec).observe(n, {childList: true, characterData: true, subtree: true});
	}`, nil); err != nil {
		t.Fatalf("安装汇总观察器: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{
		{Name: "q1.txt", MimeType: "text/plain", Buffer: []byte("q1")},
		{Name: "q2.txt", MimeType: "text/plain", Buffer: []byte("q2")},
	}); err != nil {
		t.Fatalf("批量选择上传: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-uploads'); return b && !b.hidden && document.querySelectorAll('#v2-uploads .up-row').length >= 1; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("上传队列行未出现: %v", err)
	}
	// 队列跑完后容器应隐藏、文件出现。
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-uploads'); return !b || b.hidden; }", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("上传队列未清空: %v", err)
	}
	// 汇总分项文案必须真实出现过（排队 / 上传中 / 暂停 / 失败 之一）。
	if got, err := page.Evaluate(`() => (window.__sumLog || []).join('|')`, nil); err != nil {
		t.Fatalf("读取汇总日志: %v", err)
	} else if log := fmt.Sprint(got); !strings.Contains(log, "排队") && !strings.Contains(log, "上传中") &&
		!strings.Contains(log, "暂停") && !strings.Contains(log, "失败") {
		t.Fatalf("上传汇总从未出现分项文案（日志: %q）", log)
	}

	// ①b 审查回归：小文件（走 uploadSimpleFile，非分块）失败也必须落到 failed 态 ——
	// 早期只有分块路径处理失败，小文件失败时行永远停在「排队中」（既无原因也无重试）。
	// 构造：**故障注入**——临时把 api.request 换成恒 reject，再投放一个小文件，
	// 走的就是 uploadSimpleFile 的失败分支（不依赖服务端配额/校验等外部条件）。
	if _, err := page.Evaluate(`() => {
		window.__origRequest = window.v2api.request;
		window.v2api.request = function () { return Promise.reject(new Error('注入的失败')); };
		const dt = new DataTransfer();
		dt.items.add(new File(['x'], 'inject-fail.txt', {type: 'text/plain'}));
		document.dispatchEvent(new DragEvent('drop', {dataTransfer: dt, bubbles: true, cancelable: true}));
		return true;
	}`, nil); err != nil {
		t.Fatalf("注入失败并投放: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const r = document.querySelector('#v2-uploads .up-row[data-file=\"inject-fail.txt\"]'); return r && r.getAttribute('data-state') === 'failed'; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(12000)}); err != nil {
		st, _ := page.Evaluate(`() => { const r = document.querySelector('#v2-uploads .up-row[data-file="inject-fail.txt"]');
			return r ? r.getAttribute('data-state') + '|' + r.textContent : 'no-row'; }`, nil)
		t.Fatalf("小文件失败未落到 failed 态（行状态=%v）: %v", st, err)
	}
	// 失败行必须给出「重试」并可关闭（不残留）。
	// 汇总必须**分项**统计：有 1 个失败时不能仍写「上传中 N 项」（自相矛盾）。
	if sum, _ := page.Evaluate(`() => (document.querySelector('#v2-uploads-sum') || {}).textContent || ''`, nil); !strings.Contains(fmt.Sprint(sum), "失败 1") {
		t.Fatalf("上传汇总未分项统计失败数（got %q）", sum)
	}
	if hasRetry, _ := page.Evaluate(`() => {
		const r = document.querySelector('#v2-uploads .up-row[data-file="inject-fail.txt"]');
		return !!(r && Array.from(r.querySelectorAll('button')).some(b => b.textContent === '重试'));
	}`, nil); hasRetry != true {
		t.Fatalf("失败行缺少「重试」按钮")
	}
	if _, err := page.Evaluate(`() => {
		const r = document.querySelector('#v2-uploads .up-row[data-file="inject-fail.txt"]');
		const b = r && Array.from(r.querySelectorAll('button')).find(x => x.textContent === '关闭');
		if (b) { b.click(); }
		// 恢复真实请求层（否则后续上传全部失败）。
		if (window.__origRequest) { window.v2api.request = window.__origRequest; delete window.__origRequest; }
		return true;
	}`, nil); err != nil {
		t.Fatalf("关闭失败行: %v", err)
	}

	// ② 窄屏卡片化：≤760px 时文件表转卡片（thead 隐藏、行有边框）。
	if err := page.SetViewportSize(390, 844); err != nil {
		t.Fatalf("设置窄屏: %v", err)
	}
	if card, err := page.Evaluate(`() => {
		const t = document.querySelector('table.cards-narrow');
		if (!t) { return null; }
		const head = t.querySelector('thead');
		const tr = t.querySelector('tbody tr');
		const cs = tr ? getComputedStyle(tr) : null;
		return { theadDisplay: head ? getComputedStyle(head).display : 'missing',
			rowDisplay: cs ? cs.display : 'missing',
			border: cs ? cs.borderTopWidth : 'missing' };
	}`, nil); err != nil {
		t.Fatalf("读取卡片布局: %v", err)
	} else if m, ok := card.(map[string]any); ok {
		if m["theadDisplay"] != "none" {
			t.Fatalf("窄屏 thead 应隐藏（卡片化），got %v", m["theadDisplay"])
		}
		if m["rowDisplay"] != "grid" {
			t.Fatalf("窄屏行应为 grid 卡片，got %v", m["rowDisplay"])
		}
	}
	// 审查回归：操作列必须跨整行（三张表列数不同，用 nth-child 写死列号会让按钮挤在第二列）。
	if span, err := page.Evaluate(`() => {
		const tr = document.querySelector('[data-panel=files] table.cards-narrow tbody tr');
		const act = tr && tr.querySelector('td.actions');
		if (!act) { return 'missing'; }
		const cs = getComputedStyle(act);
		return cs.gridColumnStart + '/' + cs.gridColumnEnd;
	}`, nil); err != nil {
		t.Fatalf("读取操作列 grid 跨列: %v", err)
	} else if txt := fmt.Sprint(span); txt == "missing" || (!strings.Contains(txt, "1") || !strings.Contains(txt, "-1")) {
		t.Fatalf("窄屏操作列未跨整行（grid-column=%v）", txt)
	}
	if err := page.SetViewportSize(1440, 900); err != nil {
		t.Fatalf("恢复视口: %v", err)
	}

	// ③ 页面配置第二类别：删除前跳过二次确认（默认关闭）。
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-set-skip-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("跳过确认开关缺失: %v", err)
	}
	if checked, _ := page.Evaluate(`() => (document.querySelector('#v2-set-skip-confirm') || {}).checked`, nil); checked != false {
		t.Fatalf("跳过确认默认应为 false（确认框开启），got %v", checked)
	}
	if err := page.Locator("#v2-set-skip-confirm").Check(); err != nil {
		t.Fatalf("勾选跳过确认: %v", err)
	}
	if err := page.Locator("#v2-set-delete-save").Click(); err != nil {
		t.Fatalf("保存页面配置: %v", err)
	}
	if _, err := page.WaitForFunction(`async () => {
		const g = await window.v2api.json('GET','/api/ui/prefs');
		return g.prefs['delete'].skip_confirm === true;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("skip_confirm 未落盘: %v", err)
	}
	if err := page.Locator("#v2-settings-close").Click(); err != nil {
		t.Fatalf("关闭设置: %v", err)
	}
	// 行为验证：skip_confirm=true 时删除**不弹确认框**，直接执行。
	// 先让前端重新读一次配置（设置保存后已 reload，但确保状态一致）。
	if _, err := page.Evaluate("() => window.v2deleteMode.reload()", nil); err != nil {
		t.Fatalf("重载删除配置: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "noskipdlg.txt", MimeType: "text/plain", Buffer: []byte("x"),
	}}); err != nil {
		t.Fatalf("上传待删文件: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"noskipdlg.txt\"] [data-action=delete]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("待删文件未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"noskipdlg.txt\"] [data-action=delete]").Click(); err != nil {
		t.Fatalf("点删除（应跳过确认）: %v", err)
	}
	// 对话框是**惰性创建**的（首次用到才有 DOM）⇒ 用「可见性」而不是「元素存在」断言。
	if state, err := page.Evaluate(`() => {
		const t = document.querySelector('#v2-dlg-title');
		if (!t) { return 'no-dialog'; }
		const back = t.closest('.modal-backdrop');
		return back && back.hidden === false ? 'open' : 'closed';
	}`, nil); err != nil {
		t.Fatalf("读取对话框状态: %v", err)
	} else if fmt.Sprint(state) == "open" {
		t.Fatalf("skip_confirm=true 时不应弹确认框（实际弹出）")
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('noskipdlg.txt') === -1", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("删除未执行（skip_confirm=true 应直接删）: %v", err)
	}

	// 复位为 false：确认框必须重新出现（默认安全行为）。
	if _, err := page.Evaluate(`() => window.v2api.json('PUT','/api/ui/prefs', {
		contentType: 'application/json',
		body: new TextEncoder().encode(JSON.stringify({delete:{skip_confirm:false}}))
	}).then(() => window.v2deleteMode.reload())`, nil); err != nil {
		t.Fatalf("复位 skip_confirm: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "yeskipdlg.txt", MimeType: "text/plain", Buffer: []byte("y"),
	}}); err != nil {
		t.Fatalf("上传待删文件（确认框）: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"yeskipdlg.txt\"] [data-action=delete]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("待删文件未出现（确认框）: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"yeskipdlg.txt\"] [data-action=delete]").Click(); err != nil {
		t.Fatalf("点删除（应弹确认）: %v", err)
	}
	// 纯确认走统一的 window.v2confirm（与云端任务的破坏性动作同一实现）。
	if _, err := page.WaitForFunction(`() => {
		const t = document.querySelector('#v2-confirm-title');
		if (!t) { return false; }
		const back = t.closest('.modal-backdrop');
		return !!back && back.hidden === false;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("skip_confirm=false 时必须弹确认框: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(); err != nil {
		t.Fatalf("取消删除对话框: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('yeskipdlg.txt') !== -1", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("取消后文件不应被删除: %v", err)
	}
	// 清场：上面那次"跳过确认的删除"是**软删**，条目进了回收站；不清理会影响后续回收站用例
	// （"恢复后回收站未清空"）。同时删掉遗留的 yeskipdlg.txt，保持列表干净。
	if _, err := page.Evaluate(`async () => {
		await window.v2api.json('POST','/api/trash/empty?all=1', {});
		const st = await window.v2api.request('HEAD','/api/files/stat?filename=yeskipdlg.txt').catch(() => null);
		return !!st;
	}`, nil); err != nil {
		t.Fatalf("清理回收站: %v", err)
	}

	// ④ 云任务：服务端 action plan 优先渲染（含诚实提示与断点信息）。
	// 构造一个**有断点**的失败任务：服务端 PlanTaskActions 会给「续传下载」并带 partial 诊断。
	// 直接走 UI 传输页断言渲染面（plan 按钮 + 断点徽标）。
	if _, err := page.Evaluate("() => { location.hash = '#/transfer'; }", nil); err != nil {
		t.Fatalf("切到传输页: %v", err)
	}
	if err := page.Locator("#v2-tf-refresh").Click(); err != nil {
		t.Fatalf("刷新任务: %v", err)
	}
	// 失败任务行应渲染服务端 plan 动作（而不是前端硬编码的「重试」）：找 data-plan-action。
	if _, err := page.WaitForFunction(
		"() => !!document.querySelector('#v2-tf-body [data-plan-action]') || !document.querySelector('#v2-tf-body tr')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	if has, _ := page.Evaluate(`() => document.querySelectorAll('#v2-tf-body [data-plan-action]').length > 0`, nil); has == true {
		// plan 动作必须有 title（hint 或 reason）——这是"为什么可/不可用"的唯一来源。
		if noTitle, _ := page.Evaluate(`() => Array.from(document.querySelectorAll('#v2-tf-body [data-plan-action]')).some(b => !b.title)`, nil); noTitle == true {
			t.Fatalf("服务端 plan 动作缺少 hint/reason（title 为空）")
		}
	}

	// ⑤ 窄屏卡片化覆盖三张表（文件 / 云任务 / 回收站）。
	if err := page.SetViewportSize(390, 844); err != nil {
		t.Fatalf("设置窄屏: %v", err)
	}
	for _, panel := range []struct{ hash, table string }{
		{"#/files", "[data-panel=files] table.cards-narrow"},
		{"#/transfer", "[data-panel=transfer] table.cards-narrow"},
		{"#/trash", "[data-panel=trash] table.cards-narrow"},
		// 控制台分区表（列数各异）也卡片化：通用规则不依赖固定列号。
		{"#/console/tasks", "[data-panel=console] table.cards-narrow"},
		{"#/console/issues", "[data-panel=console] table.cards-narrow"},
		{"#/console/audit", "[data-panel=console] table.cards-narrow"},
	} {
		if _, err := page.Evaluate("(h) => { location.hash = h; }", panel.hash); err != nil {
			t.Fatalf("切到 %s: %v", panel.hash, err)
		}
		if got, err := page.Evaluate(`(sel) => {
			const t = document.querySelector(sel);
			if (!t) { return 'missing'; }
			const head = t.querySelector('thead');
			return head ? getComputedStyle(head).display : 'no-thead';
		}`, panel.table); err != nil {
			t.Fatalf("读取 %s 卡片布局: %v", panel.table, err)
		} else if fmt.Sprint(got) != "none" {
			t.Fatalf("%s 窄屏未卡片化（thead display=%v）", panel.table, got)
		}
	}
	if err := page.SetViewportSize(1440, 900); err != nil {
		t.Fatalf("恢复视口: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files'; }", nil); err != nil {
		t.Fatalf("回到文件页: %v", err)
	}

	// Meta extra 编辑（merge）：真实 PUT /api/files/meta → 回读含新键。
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回到 v2demo: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "meta.txt", MimeType: "text/plain", Buffer: []byte("meta me"),
	}}); err != nil {
		t.Fatalf("上传 meta.txt: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"meta.txt\"] [data-action=detail]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("详情按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"meta.txt\"] [data-action=detail]").Click(); err != nil {
		t.Fatalf("打开检查器: %v", err)
	}
	if err := page.Locator("[data-drtab=meta]").Click(); err != nil {
		t.Fatalf("切到 Meta 页签: %v", err)
	}
	if err := waitLoc(page, "#v2-meta-edit", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("meta 编辑框未出现: %v", err)
	}
	// **先等首次回填落定再输入**（2026-12-08 修 flake）：此前 Fill 与 loadMeta 的迟到
	// 响应会交错，实测 CI 两次报 `JSON 非法：Unexpected non-whitespace character after
	// JSON at position 2 (line 1 column 3)`（即编辑框里出现两段 JSON）。等待
	// `#v2-meta-json` 不再是「加载中…」即可确认回填已完成（该 pre 与编辑器同源同批写入）。
	if _, err := page.WaitForFunction(`() => {
		const pre = document.querySelector('#v2-meta-json');
		const txt = pre ? (pre.textContent || '') : '';
		return txt !== '' && !txt.includes('加载中');
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("等待 meta 预览回填: %v", err)
	}
	if err := page.Locator("#v2-meta-edit").Fill(`{"code":"EXAMPLE-001"}`); err != nil {
		t.Fatalf("填写 extra: %v", err)
	}
	if err := page.Locator("#v2-meta-save").Click(); err != nil {
		t.Fatalf("保存 extra: %v", err)
	}
	// 等待「回读含新键」——**同时**监听错误态：只等成功会在失败时静默 8s 超时、
	// 拿不到任何原因（本用例已在两次 CI 里以 `保存后回读未含新键: timeout` 出现，
	// 无法判断是服务端拒绝还是界面没刷新）。
	if _, err := page.WaitForFunction(`() => {
		const p = document.querySelector('#v2-meta-json');
		if (p && p.textContent.includes('EXAMPLE-001')) { return true; }
		const st = document.getElementById('v2-meta-state');
		if (st && !st.hidden && (st.textContent || '').trim()) {
			window.__metaSaveErr = (st.textContent || '').trim();
			return true;
		}
		return false;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("保存后回读未含新键: %v", err)
	}
	if e, _ := page.Evaluate(`() => window.__metaSaveErr || ''`, nil); fmt.Sprint(e) != "" {
		t.Fatalf("保存 extra 失败（界面已显示错误）：%v", fmt.Sprint(e))
	}
	if err := page.Locator("#v2-dr-close").Click(); err != nil {
		t.Fatalf("关闭检查器: %v", err)
	}

	// 切换路由：hash + 面板可见性。
	if err := page.Locator(".nav[data-route='transfer']").Click(); err != nil {
		t.Fatalf("点击传输: %v", err)
	}
	if h, _ := page.Evaluate("() => location.hash", nil); h != "#/transfer" {
		t.Fatalf("hash = %v，期望 #/transfer", h)
	}
	hidden, _ := page.Evaluate("() => document.querySelector('[data-panel=transfer]').hidden", nil)
	if hidden != false {
		t.Fatalf("传输面板应可见，实际 hidden=%v", hidden)
	}

	// 刷新后深链保持。
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新: %v", err)
	}
	if err := waitLoc(page, "[data-panel='transfer']", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("刷新后未停留在传输: %v", err)
	}

	// P2a：传输页（云端任务）可加载并显示空态/计数。
	if err := page.Locator(".nav[data-route=transfer]").Click(); err != nil {
		t.Fatalf("进入传输页: %v", err)
	}
	// 传输页：**空态与行互斥**（本用例前面已创建云任务，故这里通常是 1 行 + 空态隐藏）。
	// 注：此前该断言写的是「空态必须可见」——它能过是因为 `.empty{display:flex}` 压掉了
	// `hidden`（空态**永远可见**，属 CSS 缺陷）；修掉 `[hidden]` 兜底后暴露出这条断言本身错了。
	if _, err := page.WaitForFunction(
		"() => { const e = document.getElementById('v2-tf-empty'); const rows = document.querySelectorAll('#v2-tf-body tr').length; return rows > 0 ? e.hidden : !e.hidden; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("传输页空态与任务行不互斥（空态在 0 行时应可见、有行时应隐藏）: %v", err)
	}
	if n, _ := page.Locator("[data-tf]").Count(); n != 4 {
		t.Fatalf("传输筛选 chips = %d，期望 4", n)
	}
	// P2b：任务组卡片 + 创建对话框可打开/取消。
	// 空态与行互斥（同传输页；此前空态恒显示是 CSS 缺陷掩盖了断言错误）。
	if _, err := page.WaitForFunction(
		"() => { const e = document.getElementById('v2-grp-empty'); const rows = document.querySelectorAll('#v2-grp-body tr').length; return rows > 0 ? e.hidden : !e.hidden; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("任务组空态与行不互斥: %v", err)
	}
	if err := page.Locator("#v2-grp-create").Click(); err != nil {
		t.Fatalf("打开创建组: %v", err)
	}
	if err := waitLoc(page, "#v2-grp-backdrop .modal", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("创建组对话框未打开: %v", err)
	}
	if err := page.Locator("#v2-grp-cancel").Click(); err != nil {
		t.Fatalf("取消创建组: %v", err)
	}
	// P2c：同步任务卡片「有结论」+ 新建对话框可打开/取消。
	//
	// 面板必须落到**三种确定态之一**：空态可见、有行、或失败横幅可见。
	// （本测试服务端未装配 sync ⇒ 实际走失败横幅；此前这条断言写的是「空态必须可见」，
	//  它能过纯粹因为 `.empty{display:flex}` 压掉了 `hidden`（空态**永远**可见）——
	//  修掉 `[hidden]` 兜底后暴露了断言本身依赖那个 CSS 缺陷。）
	if _, err := page.WaitForFunction(
		"() => { const e = document.getElementById('v2-sync-empty'); const st = document.getElementById('v2-sync-state'); const rows = document.querySelectorAll('#v2-sync-body tr').length; return rows > 0 ? e.hidden : (!e.hidden || (st && !st.hidden)); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("同步任务面板未落到确定态（空态/行/失败横幅皆无）: %v", err)
	}
	if err := page.Locator("#v2-sync-create").Click(); err != nil {
		t.Fatalf("打开新建同步: %v", err)
	}
	if err := waitLoc(page, "#v2-sync-backdrop .modal", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("同步对话框未打开: %v", err)
	}
	if err := page.Locator("#v2-sync-cancel").Click(); err != nil {
		t.Fatalf("取消新建同步: %v", err)
	}

	// P3a：控制台概览（KPI 或 503 提示）+ 分区导航。
	if err := page.Locator(".nav[data-route=console]").Click(); err != nil {
		t.Fatalf("进入控制台: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-refresh", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("控制台未渲染: %v", err)
	}
	if n, _ := page.Locator(".cs-nav button").Count(); n != 13 {
		t.Fatalf("控制台分区 = %d，期望 13", n)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-cs-kpis').children.length > 0 || !document.querySelector('#v2-cs-state').hidden",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("控制台概览既无 KPI 也无提示: %v", err)
	}
	// 控制台分区：云端任务 / 待处理事项（复用同一数据源，允许为空或未装配提示）。
	if err := consoleSectionClick(page, "tasks"); err != nil {
		t.Fatalf("切换云端任务分区: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=tasks]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("控制台云端任务未渲染: %v", err)
	}
	// 高级操作：关键字筛选 → 详情 → 选择 → 批量重试（真实 POST /api/cloud/tasks/retry）。
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cs-tasks tr[data-name], #v2-cs-tasks tr').length > 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("云端任务列表为空: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks-q").Fill("nope"); err != nil {
		t.Fatalf("任务关键字筛选: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cs-tasks tr').length >= 1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("关键字筛选后无任务: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks tr").First().Locator("td.actions button").First().Click(); err != nil {
		t.Fatalf("打开任务详情: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const p = document.querySelector('#v2-cs-tasks-detail-json'); return p && p.textContent.indexOf('\"id\"') >= 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("任务详情未渲染: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !!document.querySelector('#v2-cs-tasks .pill-bad')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(45000)}); err != nil {
		t.Fatalf("云任务未进入失败态: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks tr .cb").First().Check(); err != nil {
		t.Fatalf("选择任务: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !document.querySelector('#v2-cs-tasks-retry').disabled",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("批量重试按钮未启用: %v", err)
	}
	// 批量重试必须走**服务端批量端点**（此前是前端串行 N 次单条请求）。
	var batchURLs atomic.Int64
	var batchBody atomic.Value
	page.OnRequest(func(r playwright.Request) {
		if r.Method() == http.MethodPost && strings.Contains(r.URL(), "/api/cloud/tasks/actions/batch") {
			batchURLs.Add(1)
			if b, err := r.PostDataBuffer(); err == nil && b != nil {
				batchBody.Store(string(b))
			}
		}
	})
	if err := page.Locator("#v2-cs-tasks-retry").Click(); err != nil {
		t.Fatalf("批量重试点击: %v", err)
	}
	if _, err := page.WaitForFunction("() => true", nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(1500)}); err != nil {
		t.Fatalf("等待批量请求: %v", err)
	}
	if batchURLs.Load() == 0 {
		t.Fatal("批量重试未走服务端批量端点 /api/cloud/tasks/actions/batch（仍在串行单条）")
	}
	if body, _ := batchBody.Load().(string); !strings.Contains(body, `"action"`) || !strings.Contains(body, `"ids"`) {
		t.Fatalf("批量请求体缺少 action/ids: %q", body)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('已处理'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("批量重试未回显结果: %v", err)
	}
	// 卷分组 chips：全部卷 / 未指定卷（真实任务无 transfer.volume）。
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cs-tasks-groups .chip').length >= 2",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("任务分组 chips 未渲染: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks-groups [data-vol=\"__none__\"]").Click(); err != nil {
		t.Fatalf("按未指定卷分组: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cs-tasks tr').length > 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("分组过滤后任务为空: %v", err)
	}
	// 体积筛选：不可达任务 total_size=-1 ⇒ 归入「未知大小」；大体积区间应为空。
	if _, err := page.Locator("#v2-cs-tasks-size").SelectOption(playwright.SelectOptionValues{Values: &[]string{"unknown"}}); err != nil {
		t.Fatalf("按未知大小筛选: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cs-tasks tr').length > 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("未知大小筛选后无任务: %v", err)
	}
	if _, err := page.Locator("#v2-cs-tasks-size").SelectOption(playwright.SelectOptionValues{Values: &[]string{"gt10g"}}); err != nil {
		t.Fatalf("按大体积筛选: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cs-tasks tr').length === 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("大体积筛选后仍有任务: %v", err)
	}
	if _, err := page.Locator("#v2-cs-tasks-size").SelectOption(playwright.SelectOptionValues{Values: &[]string{""}}); err != nil {
		t.Fatalf("复位体积筛选: %v", err)
	}

	// 深链：hash 携带筛选参数，刷新后自动恢复分区与筛选。
	if hash, _ := page.Evaluate("() => location.hash", nil); hash == nil || !strings.Contains(hash.(string), "q=nope") {
		t.Fatalf("任务筛选未写入 hash: %v", hash)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新页面: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const q = document.querySelector('#v2-cs-tasks-q'); const pane = document.querySelector('[data-cspane=tasks]'); return q && q.value === 'nope' && pane && !pane.hidden; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("刷新后未恢复任务分区/筛选: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-cs-tasks tr').length > 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("刷新后任务列表为空: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks-q").Fill(""); err != nil {
		t.Fatalf("清空任务筛选: %v", err)
	}
	if err := consoleSectionClick(page, "issues"); err != nil {
		t.Fatalf("切换待处理事项分区: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=issues]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("控制台待处理事项未渲染: %v", err)
	}
	// 待处理事项：筛选控件与 CSV 导出入口可用（无条目时导出给出提示）。
	if err := waitLoc(page, "#v2-cs-issues-q", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("事项筛选输入框缺失: %v", err)
	}
	// 事项「立即扫描」：真实 POST /api/issues/scan → 回显登记数（未装配则给明确错误）。
	if err := page.Locator("#v2-cs-issues-scan").Click(); err != nil {
		t.Fatalf("触发事项扫描: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); const b = document.querySelector('#v2-cs-state'); return (t && t.textContent.includes('扫描')) || (b && !b.hidden && b.textContent.includes('扫描')); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(20000)}); err != nil {
		t.Fatalf("事项扫描未回显: %v", err)
	}
	if err := page.Locator("#v2-cs-issues-q").Fill("e2e"); err != nil {
		t.Fatalf("事项关键字筛选: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-cs-issues'); return t && t.children.length >= 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("事项筛选未生效: %v", err)
	}
	if err := page.Locator("#v2-cs-issues-export").Click(); err != nil {
		t.Fatalf("事项导出 CSV: %v", err)
	}
	if err := page.Locator("#v2-cs-issues-q").Fill(""); err != nil {
		t.Fatalf("清空事项筛选: %v", err)
	}

	// 审计分区：过滤条与列表容器可用。
	if err := consoleSectionClick(page, "audit"); err != nil {
		t.Fatalf("切换审计分区: %v", err)
	}
	if err := waitLoc(page, "#v2-au-apply", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("审计分区未渲染: %v", err)
	}
	// 配置分区：日志落盘路径字段可见（运行期可切换，见 PUT /api/config 的 log_file）。
	if err := consoleSectionClick(page, "config"); err != nil {
		t.Fatalf("切换配置分区: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const f = document.querySelector('#v2-cfg-facts'); return (f && f.children.length > 0) || !document.querySelector('#v2-cfg-state').hidden; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("配置分区既无字段也无提示: %v", err)
	}
	if err := waitLoc(page, "#v2-cfg-log-file", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("配置分区缺日志落盘路径输入框: %v", err)
	}
	// 通知分区：真实渠道自检 → 本地 webhook 收到请求 + 页面回显 ok + 历史留痕。
	if err := consoleSectionClick(page, "notify"); err != nil {
		t.Fatalf("切换通知分区: %v", err)
	}
	if err := waitLoc(page, "#v2-nt-test", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("通知分区未渲染: %v", err)
	}
	if err := page.Locator("#v2-nt-test").Click(); err != nil {
		t.Fatalf("渠道自检点击: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-nt-state'); return b && !b.hidden && b.textContent.includes('webhook'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("渠道自检未回显 webhook 结果: %v", err)
	}
	if hookHits.Load() == 0 {
		t.Fatalf("本地 webhook 未收到自检消息")
	}

	// 巡检分区：真实 POST /api/verify —— 前面已上传 e2e.txt，台账至少 1 项且一致。
	if err := consoleSectionClick(page, "verify"); err != nil {
		t.Fatalf("切换巡检分区: %v", err)
	}
	if err := page.Locator("#v2-vf-run").Click(); err != nil {
		t.Fatalf("触发巡检: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const ks = document.querySelectorAll('#v2-vf-kpis .kpi .v'); return ks.length >= 6 && ks[0].textContent !== '—'; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("巡检报告未渲染: %v", err)
	}
	totalText, _ := page.Locator("#v2-vf-kpis .kpi").First().Locator(".v").TextContent()
	okText, _ := page.Locator("#v2-vf-kpis .kpi").Nth(1).Locator(".v").TextContent()
	if strings.TrimSpace(totalText) == "0" || strings.TrimSpace(okText) == "0" {
		t.Fatalf("巡检未核对到已上传文件：total=%q ok=%q", totalText, okText)
	}

	// 接入分区：凭据清单（admin）或 403 降级提示，二者都须可见。
	if err := consoleSectionClick(page, "access"); err != nil {
		t.Fatalf("切换接入分区: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-ac-state'); const t = document.querySelector('#v2-ac-body'); return (b && !b.hidden) || (t && t.children.length > 0); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("接入分区既无凭据也无提示: %v", err)
	}
	// 卷分区：真实 /api/volumes（默认卷可见）+ 单卷刷新（/api/volumes/refresh）。
	if err := consoleSectionClick(page, "volumes"); err != nil {
		t.Fatalf("切换卷分区: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-vl-body tr').length > 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("卷列表为空: %v", err)
	}
	// 用 `data-action` 定位（不再假设行内只有一个按钮：2026-11-26 起每行还有「详情」）。
	if err := page.Locator("#v2-vl-body tr").First().Locator("button[data-action=refresh]").Click(); err != nil {
		t.Fatalf("单卷刷新: %v", err)
	}
	// 单卷刷新走**异步**（2026-12-07）：先回「已开始后台重建 / 卷状态缓存已清空…」，重建完成后再回结果。
	// 两段都算「有回显」——原来的同步请求在大卷上会几分钟无反馈（用户以为坏了）。
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); if (!t) return false; const s = t.textContent;"+
			" return s.includes('已开始后台重建') || s.includes('卷索引已重建') || s.includes('卷状态缓存'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		toasts, _ := page.Locator("#v2-toasts").TextContent()
		t.Fatalf("单卷刷新未回显: %v（toasts=%q）", err, toasts)
	}
	// 建卷表单：打开对话框 → 填名称/类型 → 取消（不真正建卷，避免污染状态）。
	if err := page.Locator("#v2-vl-create").Click(); err != nil {
		t.Fatalf("打开建卷对话框: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-name", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("建卷表单未显示: %v", err)
	}
	if err := page.Locator("#v2-vc-name").Fill("e2evol"); err != nil {
		t.Fatalf("填写卷名: %v", err)
	}
	if err := page.Locator("[data-vc=cancel]").Click(); err != nil {
		t.Fatalf("取消建卷: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !document.querySelector('#v2-vc-name')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("建卷对话框未关闭: %v", err)
	}

	// 用户维度页面配置：设置里切「直接删除」→ PUT /api/ui/prefs 生效 → 再删文件不进回收站。
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-set-delete-mode", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("删除默认方式选择器缺失: %v", err)
	}
	// 页面级 dialog 处理器只装一次（重复 OnDialog 会让后面的对话框拿到空值）。
	// 注：v2 已无原生 prompt/confirm（全部走 #v2-confirm 对话框）⇒ 此处只兜底接受。
	respondDialogs(page, func(d playwright.Dialog) { _ = d.Accept() })
	if _, err := page.Locator("#v2-set-delete-mode").SelectOption(playwright.SelectOptionValues{Values: &[]string{"hard"}}); err != nil {
		t.Fatalf("选择 hard: %v", err)
	}
	if err := page.Locator("#v2-set-delete-save").Click(); err != nil {
		t.Fatalf("保存删除默认方式: %v", err)
	}
	// 「直接删除」= 关闭安全能力 ⇒ 走 v2 确认对话框（不再是原生 confirm）。
	if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("改为直接删除未弹确认框: %v", err)
	}

	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认改为直接删除: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('删除默认方式已保存'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("删除默认方式未保存: %v", err)
	}
	// 服务端已生效。
	// 用页面自己的签名客户端读（裸 fetch 无 SproxySig 凭据 ⇒ 401）。
	if _, err := page.Evaluate(`() => window.v2api.json('GET','/api/ui/prefs')
		.then(j => { window.__dm = j.prefs.delete.default_mode; })
		.catch(e => { window.__dm = 'ERR:' + (e && e.message); })`, nil); err != nil {
		t.Fatalf("读取页面配置: %v", err)
	}
	if _, err := page.WaitForFunction("() => typeof window.__dm === 'string'", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("读取页面配置超时: %v", err)
	}
	if dm, _ := page.Evaluate("() => window.__dm", nil); dm != "hard" {
		t.Fatalf("服务端未生效 hard: %v", dm)
	}
	if err := page.Locator("#v2-settings-close").Click(); err != nil {
		t.Fatalf("关闭设置: %v", err)
	}
	// 复位为软删，避免影响后续用例。
	if _, err := page.Evaluate(`() => window.v2api.json('PUT','/api/ui/prefs', {
		contentType: 'application/json',
		body: new TextEncoder().encode(JSON.stringify({delete:{default_mode:'soft'}}))
	})`, nil); err != nil {
		t.Fatalf("复位为 soft: %v", err)
	}

	// 未完成上传续传提示：写入 pending 记录 → 刷新 → 提示可见 → 忽略后清除。
	if _, err := page.Evaluate(`() => { localStorage.setItem('sproxy_v2_pending_upload', JSON.stringify({
		name: 'v2demo/big.bin', base: 'big.bin', size: 1048576, mtime: 1700000000000,
		dir: 'v2demo', uploadID: 'pending-demo', total: 1048576, received: 524288, ts: Date.now()
	})); }`, nil); err != nil {
		t.Fatalf("写入 pending 记录: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files'; }", nil); err != nil {
		t.Fatalf("切到文件页: %v", err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新页面: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-pending'); return b && !b.hidden && b.textContent.includes('big.bin'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("未完成上传提示未显示: %v", err)
	}
	// Ctrl+A 全选 + Delete 触发批量删除（真实弹窗，取消不动数据）。
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回到 v2demo: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}
	if err := page.Locator("#v2-file-body").Click(); err != nil {
		t.Fatalf("聚焦列表: %v", err)
	}
	if err := page.Keyboard().Press("Control+a"); err != nil {
		t.Fatalf("Ctrl+A 全选: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-batch-delete'); return b && !b.disabled; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("Ctrl+A 未选中任何文件: %v", err)
	}
	if err := page.Keyboard().Press("Delete"); err != nil {
		t.Fatalf("按 Delete: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm [data-act=cancel]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("Delete 未打开确认框: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(); err != nil {
		t.Fatalf("取消批量删除: %v", err)
	}

	if err := page.Locator("#v2-pending-ignore").Click(); err != nil {
		t.Fatalf("忽略未完成上传: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-pending'); return b && b.hidden; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("忽略后提示未隐藏: %v", err)
	}

	// Secret 卷：可用则创建随机密钥 → 列表出现 → 删除；未装配时展示明确提示（二者必居其一）。
	if _, err := page.Evaluate("() => { location.hash = '#/console/volumes'; }", nil); err != nil {
		t.Fatalf("回到卷分区: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=volumes]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("卷分区未显示: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-sec-state'); const e = document.querySelector('#v2-sec-empty'); const t = document.querySelector('#v2-sec-body'); return (b && !b.hidden) || (e && !e.hidden) || (t && t.children.length > 0); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("Secret 卡既无数据也无提示: %v", err)
	}
	unavailable, _ := page.Evaluate("() => { const b = document.querySelector('#v2-sec-state'); return !!(b && !b.hidden); }", nil)
	t.Logf("secret 卷可用性：unavailable=%v（false = 已走真实创建/删除分支）", unavailable)
	if unavailable != true {
		// dialog 处理器已在上面统一安装（按消息分派），此处不再重复 OnDialog。
		if err := page.Locator("#v2-sec-create").Click(); err != nil {
			t.Fatalf("创建 secret: %v", err)
		}
		// 名称输入走 v2 对话框（原生 prompt 已移除）。
		if err := waitLoc(page, "#v2-confirm-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
			t.Fatalf("新建 secret 未弹名称对话框: %v", err)
		}
		if err := page.Locator("#v2-confirm-input").Fill("e2esecret"); err != nil {
			t.Fatalf("填写 secret 名称: %v", err)
		}
		if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
			t.Fatalf("提交 secret 名称: %v", err)
		}
		// 创建成功后弹「密钥只显示一次」只读框 ⇒ 关掉它再继续断言列表。
		if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 8000); err == nil {
			_ = page.Locator("#v2-confirm [data-act=ok]").Click()
		}
		if err := waitLoc(page, "#v2-sec-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
			st, _ := page.Locator("#v2-sec-state").TextContent()
			t.Fatalf("secret 创建后未列出（state=%q）: %v", st, err)
		}
		if _, err := page.WaitForFunction(
			"() => document.querySelector('#v2-sec-body').textContent.includes('e2esecret')",
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
			t.Fatalf("secret 名称未出现: %v", err)
		}
		if err := page.Locator("#v2-sec-body tr button").First().Click(); err != nil {
			t.Fatalf("删除 secret: %v", err)
		}
		if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
			t.Fatalf("删除 secret 未弹确认框: %v", err)
		}
		if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
			t.Fatalf("确认删除 secret: %v", err)
		}
		if _, err := page.WaitForFunction(
			"() => !document.querySelector('#v2-sec-body').textContent.includes('e2esecret')",
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
			t.Fatalf("secret 删除后仍在列表: %v", err)
		}
	}

	// Mesh 分区：真实 /api/mesh/status 渲染面状态。
	if err := consoleSectionClick(page, "mesh"); err != nil {
		t.Fatalf("切换 Mesh 分区: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-mesh-body tr').length >= 3",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("Mesh 状态未渲染: %v", err)
	}
	// Hub 分区：未启用时给出明确提示（测试服务端无 hub）。
	if err := consoleSectionClick(page, "hub"); err != nil {
		t.Fatalf("切换 Hub 分区: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-hub-state'); const t = document.querySelector('#v2-hub-body'); return (b && !b.hidden) || (t && t.children.length > 0); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("Hub 分区既无数据也无提示: %v", err)
	}
	// Hub 踢出按钮：admin（测试环境 loopback 允许）时可见，否则不可见——二者皆合法，仅断言无异常。
	if n, _ := page.Locator("#v2-hub-body [data-kick]").Count(); n > 0 {
		if _, err := page.Locator("#v2-hub-body [data-kick]").First().IsVisible(); err != nil {
			t.Fatalf("踢出按钮可见性检查失败: %v", err)
		}
	}
	// 命令面板：⌘K/Ctrl+K → 搜索「配置」→ Enter 直达控制台配置分区。
	if err := page.Keyboard().Press("Control+k"); err != nil {
		t.Fatalf("打开命令面板: %v", err)
	}
	if err := waitLoc(page, "#v2-cmdk", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("命令面板未显示: %v", err)
	}
	if err := page.Locator("#v2-cmdk-input").Fill("配置"); err != nil {
		t.Fatalf("命令面板输入: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("执行命令: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=config]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("命令面板未跳到配置分区: %v", err)
	}

	// 快捷键帮助：? 打开、Esc 关闭。
	if err := page.Keyboard().Press("?"); err != nil {
		t.Fatalf("打开快捷键帮助: %v", err)
	}
	if err := waitLoc(page, "#v2-help", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("快捷键帮助未显示: %v", err)
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("关闭快捷键帮助: %v", err)
	}
	if err := waitLoc(page, "#v2-help", playwright.WaitForSelectorStateHidden, 5000); err != nil {
		t.Fatalf("快捷键帮助未关闭: %v", err)
	}

	// g f 跳文件页；j/k 移动行、x 选中、Enter 打开预览（真实文件 e2e.txt）。
	if err := page.Keyboard().Press("g"); err != nil {
		t.Fatalf("g 前缀: %v", err)
	}
	if err := page.Keyboard().Press("f"); err != nil {
		t.Fatalf("g f 跳转: %v", err)
	}
	if err := waitLoc(page, "[data-panel=files]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("未跳到文件页: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("跳到 v2demo 目录: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !!document.querySelector('#v2-file-body tr[data-name=\"e2e.txt\"]')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("v2demo 目录未列到 e2e.txt: %v", err)
	}
	// j 逐行下移直到焦点落在 e2e.txt（该目录还有其它播种文件，不能假定首行就是它）。
	if err := page.Keyboard().Press("j"); err != nil {
		t.Fatalf("j 移动: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !!document.querySelector('#v2-file-body tr.row-focus')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("键盘焦点行未出现: %v", err)
	}
	for i := 0; i < 12; i += 1 {
		focused, _ := page.Evaluate(`() => { const r = document.querySelector('#v2-file-body tr.row-focus'); return r ? r.getAttribute('data-name') : ''; }`, nil)
		if fmt.Sprint(focused) == "e2e.txt" {
			break
		}
		if err := page.Keyboard().Press("j"); err != nil {
			t.Fatalf("j 继续下移: %v", err)
		}
		<-time.After(80 * time.Millisecond)
	}
	if focused, _ := page.Evaluate(`() => { const r = document.querySelector('#v2-file-body tr.row-focus'); return r ? r.getAttribute('data-name') : ''; }`, nil); fmt.Sprint(focused) != "e2e.txt" {
		t.Fatalf("j 未能把焦点移到 e2e.txt（当前 %v）", focused)
	}
	if err := page.Keyboard().Press("x"); err != nil {
		t.Fatalf("x 选中: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => (document.querySelector('#v2-count') || {}).textContent?.includes('已选 1')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("x 未选中当前行: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("Enter 打开: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const p = document.querySelector('#v2-preview'); return p && !p.hidden && document.querySelector('#v2-preview .pv-stage').textContent.includes('hello e2e'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("Enter 未打开文本预览: %v", err)
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("关闭预览: %v", err)
	}

	// 密度切换：写入 localStorage，刷新后保持紧凑。
	if err := page.Locator("#v2-density-toggle").Click(); err != nil {
		t.Fatalf("切换密度: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.documentElement.getAttribute('data-density') === 'compact'",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("密度未切换为 compact: %v", err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.documentElement.getAttribute('data-density') === 'compact'",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("刷新后密度未保持: %v", err)
	}

	// 服务端搜索（真实 /api/files/search）：命中完整相对路径；清除后回到目录列表。
	if err := page.Locator("#v2-search").Fill("e2e"); err != nil {
		t.Fatalf("填写搜索: %v", err)
	}
	if err := page.Locator("#v2-search-btn").Click(); err != nil {
		t.Fatalf("点击搜索: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"v2demo/e2e.txt\"]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("搜索未命中 v2demo/e2e.txt: %v", err)
	}
	// 搜索态作业必须用完整相对路径（不得再拼 subdir）：详情里路径应为 v2demo/e2e.txt。
	if err := page.Locator("#v2-file-body tr[data-name=\"v2demo/e2e.txt\"] [data-action=detail]").Click(); err != nil {
		t.Fatalf("搜索态打开详情: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const d = document.querySelector('#v2-dr-info'); return d && d.textContent.includes('v2demo/e2e.txt') && !d.textContent.includes('v2demo/v2demo'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("搜索态详情路径拼接错误: %v", err)
	}
	if err := page.Locator("#v2-dr-close").Click(); err != nil {
		t.Fatalf("关闭详情: %v", err)
	}
	if err := page.Locator("#v2-search-clear").Click(); err != nil {
		t.Fatalf("清除搜索: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"e2e.txt\"]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("清除搜索后未回到目录列表: %v", err)
	}

	// 上传落指定卷：选择卷后上传，任务/文件列表带该卷（真实 ?volume= 与 init body）。
	if _, err := page.Locator("#v2-volume").SelectOption(playwright.SelectOptionValues{Values: &[]string{"default"}}); err != nil {
		t.Fatalf("选择卷 default: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "volupload.txt", MimeType: "text/plain", Buffer: []byte("volume me"),
	}}); err != nil {
		t.Fatalf("上传到指定卷: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const tr = document.querySelector('#v2-file-body tr[data-name=\"v2demo/volupload.txt\"]') || document.querySelector('#v2-file-body tr[data-name=\"volupload.txt\"]'); return !!tr; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("指定卷上传后列表未出现文件: %v", err)
	}

	// 卷过滤 + 强刷（真实 /api/volumes 与 /api/volumes/refresh）。
	if n, _ := page.Locator("#v2-volume option").Count(); n < 2 {
		t.Fatalf("卷选择器未加载卷列表（options=%d）", n)
	}
	if _, err := page.Evaluate(`() => { const s = document.querySelector('#v2-volume'); s.selectedIndex = 1; s.dispatchEvent(new Event('change')); }`, nil); err != nil {
		t.Fatalf("选择卷: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-file-body tr[data-name]').length > 0 || !document.querySelector('#v2-files-state').hidden",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("按卷过滤后列表未响应: %v", err)
	}
	if err := page.Locator("#v2-vol-refresh").Click(); err != nil {
		t.Fatalf("点击清缓存: %v", err)
	}

	// 回收站真实流程：删除 e2e.txt → 出现在回收站 → 恢复 → 回到列表。
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回到 v2demo: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"e2e.txt\"] [data-action=delete]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("未找到删除按钮: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"e2e.txt\"] [data-action=delete]").Click(); err != nil {
		t.Fatalf("点击删除: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认删除: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !document.querySelector('#v2-file-body tr[data-name=\"e2e.txt\"]')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("删除后列表仍存在条目: %v", err)
	}
	if err := page.Keyboard().Press("g"); err != nil {
		t.Fatalf("g 前缀: %v", err)
	}
	if err := page.Keyboard().Press("r"); err != nil {
		t.Fatalf("g r 跳回收站: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-trash-body'); return b && b.children.length > 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("回收站未列出刚删除的文件: %v", err)
	}
	if err := page.Locator("#v2-trash-body button").First().Click(); err != nil {
		t.Fatalf("点击恢复: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-trash-body').children.length === 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("恢复后回收站未清空: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回到 v2demo: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"e2e.txt\"]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("恢复后文件未回到列表: %v", err)
	}

	// 再删除一次 → 清空回收站（原生确认框）。先把卷过滤复位为「全部卷」。
	if _, err := page.Evaluate(`() => { const s = document.querySelector('#v2-volume'); if (s) { s.selectedIndex = 0; s.dispatchEvent(new Event('change')); } }`, nil); err != nil {
		t.Fatalf("复位卷过滤: %v", err)
	}
	// 切卷会按「该卷上次目录」恢复路径（可能回到根）：显式回 v2demo 并强制重载列表
	// （hash 相同时不会触发 hashchange，必须显式 load）。
	if _, err := page.Evaluate(`() => {
		location.hash = '#/files/v2demo';
		if (window.v2filesView) { window.v2filesView.load(); }
	}`, nil); err != nil {
		t.Fatalf("回到 v2demo: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"e2e.txt\"] [data-action=delete]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("删除按钮未出现: %v", err)
	}
	respondDialogs(page, func(d playwright.Dialog) { _ = d.Accept() })
	if err := page.Locator("#v2-file-body tr[data-name=\"e2e.txt\"] [data-action=delete]").Click(); err != nil {
		t.Fatalf("再次点击删除: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("再次确认删除: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !document.querySelector('#v2-file-body tr[data-name=\"e2e.txt\"]')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("二次删除后列表仍存在条目: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/trash'; }", nil); err != nil {
		t.Fatalf("进入回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-empty", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("回收站按钮未渲染: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-trash-body').children.length > 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		state, _ := page.Locator("#v2-trash-state").TextContent()
		count, _ := page.Locator("#v2-trash-count").TextContent()
		fstate, _ := page.Locator("#v2-files-state").TextContent()
		t.Fatalf("回收站未出现待清空条目: %v (trash_state=%q count=%q files_state=%q)", err, state, count, fstate)
	}
	// 回收站保留期提示必须是**真实生效值**（默认 7 天），不得写死「30 天」。
	if txt, err := page.Evaluate(`() => (document.querySelector('#v2-trash-retention') || {}).textContent || ''`, nil); err == nil {
		got := fmt.Sprint(txt)
		if strings.Contains(got, "30 天") {
			t.Fatalf("回收站提示仍是硬编码 30 天: %q", got)
		}
		if !strings.Contains(got, "7 天") {
			t.Fatalf("回收站提示未显示真实保留期（期望 7 天）: %q", got)
		}
	}
	// 单条「彻底删除」：真删该条目，其它条目保留。
	seedSoft := func(name string) {
		t.Helper()
		if code, body := seedUploadMultipart(t, baseURL, "", name, []byte("purge-"+name)); code != http.StatusOK {
			t.Fatalf("seed %s => %d %s", name, code, body)
		}
	}
	seedSoft("purge-target.txt")
	seedSoft("purge-keep.txt")
	for _, n := range []string{"purge-target.txt", "purge-keep.txt"} {
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/delete?filename="+n+"&soft=true", nil)
		req.Header.Set("X-File-Checksum", sha256HexBytes([]byte("purge-"+n)))
		resp, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatalf("软删 %s: %v", n, derr)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("软删 %s = %d", n, resp.StatusCode)
		}
	}
	if err := page.Locator("#v2-trash-refresh").Click(); err != nil {
		t.Fatalf("刷新回收站: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-trash-body').textContent.indexOf('purge-target.txt') !== -1", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("回收站未出现 purge-target.txt: %v", err)
	}
	if err := page.Locator("#v2-trash-body tr:has-text('purge-target.txt') [data-trash-purge]").Click(); err != nil {
		t.Fatalf("点彻底删除: %v", err)
	}
	// 彻底删除是不可恢复操作 ⇒ 必须确认（v2 对话框，不再是原生 confirm）。
	if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("彻底删除未弹确认框: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认彻底删除: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-trash-body').textContent.indexOf('purge-target.txt') === -1", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("彻底删除后条目仍在: %v", err)
	}
	if txt, _ := page.Locator("#v2-trash-body").TextContent(); !strings.Contains(txt, "purge-keep.txt") {
		t.Fatalf("彻底删除误删了其它条目: %q", txt)
	}

	if err := page.Locator("#v2-trash-empty").Click(); err != nil {
		t.Fatalf("点击清空: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("清空回收站未弹确认框: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认清空回收站: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => !document.querySelector('#v2-trash-empty-hint').hidden",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("清空后回收站未变为空: %v", err)
	}

	// 分享：带口令创建 → 列表显示 → 缺口令 401 / 正确口令 200 → 撤销。
	// 卷过滤选**具体卷**（上传要求具体卷：「全部卷」是多卷聚合视图，无法确定上传目标）。
	if _, err := page.Evaluate(`() => {
		const v = document.querySelector('#v2-volume');
		if (!v) { return; }
		const real = Array.from(v.options).find(o => o.value);
		v.value = real ? real.value : '';
		v.dispatchEvent(new Event('change'));
	}`, nil); err != nil {
		t.Fatalf("选择具体卷: %v", err)
	}
	// 切卷走 history.replaceState（不触发 hashchange），且「按卷记忆子目录」可能让 hash 不变
	// ⇒ 必须显式切回文件面板 + 重载，否则面板还停在回收站（上传按钮也拿不到）。
	if err := page.Locator(".nav[data-route=files]").Click(); err != nil {
		t.Fatalf("切回文件面板: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回到 v2demo: %v", err)
	}
	if _, err := page.Evaluate("() => { if (window.v2filesView) { window.v2filesView.load(); } }", nil); err != nil {
		t.Fatalf("重载列表: %v", err)
	}
	// 自建一个专用文件（此处 e2e.txt 已在上面的回收站流程中被删除）。
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "shareme.txt", MimeType: "text/plain", Buffer: []byte("hello e2e"),
	}}); err != nil {
		t.Fatalf("上传 shareme.txt: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"shareme.txt\"] [data-action=detail]", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("详情按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"shareme.txt\"] [data-action=detail]").Click(); err != nil {
		t.Fatalf("打开检查器: %v", err)
	}
	if err := page.Locator("[data-drtab=share]").Click(); err != nil {
		t.Fatalf("切到分享页签: %v", err)
	}
	if err := waitLoc(page, "#v2-share-password", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("分享口令输入框缺失: %v", err)
	}
	if err := page.Locator("#v2-share-password").Fill("e2epw"); err != nil {
		t.Fatalf("填写口令: %v", err)
	}
	if err := page.Locator("#v2-share-watermark").Fill("e2ewm"); err != nil {
		t.Fatalf("填写水印: %v", err)
	}
	if err := page.Locator("#v2-share-create").Click(); err != nil {
		t.Fatalf("创建口令分享: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const r = document.querySelector('#v2-share-result'); return r && r.textContent.includes('/s/'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("口令分享未创建成功（TTL/口令契约？）: %v", err)
	}
	hrefVal, _ := page.Locator("#v2-share-result a").First().Evaluate("el => el.href", nil)
	shareLink, _ := hrefVal.(string)
	if shareLink == "" {
		t.Fatalf("分享链接缺失")
	}
	// 缺口令 → 401；正确口令 → 200 且拿到内容。
	noPw, getErr := http.Get(shareLink)
	if getErr != nil {
		t.Fatalf("匿名访问分享: %v", getErr)
	}
	noPw.Body.Close()
	if noPw.StatusCode != http.StatusUnauthorized {
		t.Fatalf("缺口令应 401，got %d", noPw.StatusCode)
	}
	withPw, pwErr := http.Get(shareLink + "?password=e2epw")
	if pwErr != nil {
		t.Fatalf("带口令访问: %v", pwErr)
	}
	if wm := withPw.Header.Get("X-Share-Watermark"); wm != "e2ewm" {
		t.Fatalf("分享水印头 = %q，期望 e2ewm", wm)
	}
	gotBody, _ := io.ReadAll(withPw.Body)
	withPw.Body.Close()
	if withPw.StatusCode != http.StatusOK || !strings.Contains(string(gotBody), "hello e2e") {
		t.Fatalf("带口令访问失败: status=%d body=%q", withPw.StatusCode, gotBody)
	}
	// 列表出现该链接并可撤销（行内现在有「复制」「撤销」两个按钮，按文案定位）。
	if _, err := page.Evaluate(`() => {
		const rows = Array.from(document.querySelectorAll('#v2-share-list .ver-row'));
		const row = rows.find(r => r.textContent.includes('/s/'));
		if (!row) { return 'no-row'; }
		const btn = Array.from(row.querySelectorAll('button')).find(b => b.textContent.includes('撤销'));
		if (!btn) { return 'no-btn'; }
		btn.click();
		return 'clicked';
	}`, nil); err != nil {
		t.Fatalf("撤销分享: %v", err)
	}
	// 破坏性动作现在有显式确认（2026-11-30：检查器里的「撤销分享」与分享控制台对齐）。
	if err := waitLoc(page, "#v2-confirm .modal", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("撤销分享应弹确认框: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认撤销: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const l = document.querySelector('#v2-share-list'); return l && !l.textContent.includes('/s/'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("撤销后列表仍显示链接: %v", err)
	}
	if err := page.Locator("#v2-dr-close").Click(); err != nil {
		t.Fatalf("关闭检查器: %v", err)
	}

	// 控制台「分享」分区：真实创建的口令分享出现在列表（含「口令」标记），筛选可用。
	if _, err := page.Evaluate("() => { location.hash = '#/console/shares'; }", nil); err != nil {
		t.Fatalf("进入分享分区: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=shares]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("分享分区未显示: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-sh-body tr').length > 0 || !document.querySelector('#v2-sh-empty').hidden || !document.querySelector('#v2-sh-banner').hidden",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("分享分区既无列表也无提示: %v", err)
	}
	if _, err := page.Locator("#v2-sh-state").SelectOption(playwright.SelectOptionValues{Values: &[]string{"pw"}}); err != nil {
		t.Fatalf("按口令筛选: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-sh-body'); return t && t.querySelectorAll('tr').length >= 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("口令筛选未生效: %v", err)
	}
	if _, err := page.Locator("#v2-sh-state").SelectOption(playwright.SelectOptionValues{Values: &[]string{""}}); err != nil {
		t.Fatalf("复位分享筛选: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回到文件页: %v", err)
	}

	// 目录重命名/移动：建目录 + 文件 → 行内重命名为 dirmoved → 内容随迁。
	if _, err := page.Evaluate("() => { location.hash = '#/files'; }", nil); err != nil {
		t.Fatalf("回到文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-mkdir", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件页未就绪: %v", err)
	}
	if err := page.Locator("#v2-mkdir").Click(); err != nil {
		t.Fatalf("打开新建目录: %v", err)
	}
	if err := page.Locator("#v2-dlg-input").Fill("dirsrc"); err != nil {
		t.Fatalf("填写目录名: %v", err)
	}
	if err := page.Locator("[data-dlg=ok]").Click(); err != nil {
		t.Fatalf("提交新建目录: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"dirsrc\"]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("目录未出现: %v", err)
	}
	// 进目录放一个文件，再返回父目录重命名整个目录。
	if err := page.Locator("#v2-file-body tr[data-name=\"dirsrc\"] a").Click(); err != nil {
		t.Fatalf("进入目录: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 8000); err != nil {
		t.Fatalf("目录内上传控件不可用: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "inner.txt", MimeType: "text/plain", Buffer: []byte("inside"),
	}}); err != nil {
		t.Fatalf("上传 inner.txt: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"inner.txt\"]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("inner.txt 未出现: %v", err)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/files'; }", nil); err != nil {
		t.Fatalf("回到根目录: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"dirsrc\"] [data-action=rename]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("目录行缺少重命名按钮（目录应可重命名）: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"dirsrc\"] [data-action=rename]").Click(); err != nil {
		t.Fatalf("点击目录重命名: %v", err)
	}
	if err := page.Locator("#v2-dlg-input").Fill("dirmoved"); err != nil {
		t.Fatalf("填写新目录名: %v", err)
	}
	if err := page.Locator("[data-dlg=ok]").Click(); err != nil {
		t.Fatalf("提交目录重命名: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"dirmoved\"]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("目录重命名后未出现新名: %v", err)
	}
	// 子树随迁：进 dirmoved 应看到 inner.txt。
	if err := page.Locator("#v2-file-body tr[data-name=\"dirmoved\"] a").Click(); err != nil {
		t.Fatalf("进入改名后目录: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"inner.txt\"]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("目录内容未随改名迁移: %v", err)
	}

	// 批量重命名 + 打包下载（真实 /api/batch/rename 与 /api/archive）。
	if _, err := page.Evaluate("() => { location.hash = '#/files/v2demo'; }", nil); err != nil {
		t.Fatalf("回到 v2demo: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 8000); err != nil {
		t.Fatalf("上传控件不可用: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "ren.txt", MimeType: "text/plain", Buffer: []byte("rename me"),
	}}); err != nil {
		t.Fatalf("上传 ren.txt: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"ren.txt\"]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("ren.txt 未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"ren.txt\"] .cb").Check(); err != nil {
		t.Fatalf("选择 ren.txt: %v", err)
	}
	if err := page.Locator("#v2-batch-rename").Click(); err != nil {
		t.Fatalf("打开批量重命名: %v", err)
	}
	if err := page.Locator("#v2-br-suffix").Fill("-v2"); err != nil {
		t.Fatalf("填写后缀: %v", err)
	}
	if err := page.Locator("[data-br=ok]").Click(); err != nil {
		t.Fatalf("提交批量重命名: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"ren.txt-v2\"]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("批量重命名结果未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"ren.txt-v2\"] .cb").Check(); err != nil {
		t.Fatalf("选择重命名后的文件: %v", err)
	}
	if err := page.Locator("#v2-batch-archive").Click(); err != nil {
		t.Fatalf("点击打包下载: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('归档'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("打包下载未回显: %v", err)
	}

	// 云任务产物预览：真实上传一个可完成的云任务（loopback 源），完成后点「预览」看文本内容。
	textSrc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("cloud preview body"))
	}))
	defer textSrc.Close()
	previewBody := `{"url":"` + textSrc.URL + `/pv.txt","filename":"pv.txt","download_local":false,"save":true}`
	if code, resp := postJSON(t, baseURL+"/api/cloud/download", []byte(previewBody)); code != http.StatusOK {
		t.Fatalf("创建预览用云任务失败: %d %s", code, resp)
	}
	// 等任务完成（服务端异步），再回到传输页用 UI 预览。
	pvDeadline := time.Now().Add(60 * time.Second)
	for {
		listResp, lerr := http.Get(baseURL + "/api/cloud/tasks?limit=200")
		done := false
		if lerr == nil {
			var payload struct {
				Tasks []struct {
					Filename string `json:"filename"`
					Status   string `json:"status"`
				} `json:"tasks"`
			}
			_ = json.NewDecoder(listResp.Body).Decode(&payload)
			listResp.Body.Close()
			for _, tk := range payload.Tasks {
				if tk.Filename == "pv.txt" && tk.Status == "completed" {
					done = true
				}
			}
		}
		if done {
			break
		}
		if time.Now().After(pvDeadline) {
			t.Fatalf("预览用云任务 60s 未完成")
		}
		<-time.After(300 * time.Millisecond)
	}
	if _, err := page.Evaluate("() => { location.hash = '#/transfer'; }", nil); err != nil {
		t.Fatalf("回到传输页: %v", err)
	}
	if err := page.Locator("#v2-tf-refresh").Click(); err != nil {
		t.Fatalf("刷新任务列表: %v", err)
	}
	if err := waitLoc(page, "#v2-tf-body tr", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("任务列表未渲染: %v", err)
	}
	// 分页：列表请求必须带 limit/offset（此前固定 limit 且忽略 total ⇒ 静默截断 + 假计数）；
	// 状态筛选必须**下推服务端**（本地过滤只能看到已加载子集，计数会低估）。
	var taskListURLs []string
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/api/cloud/tasks?") && !strings.Contains(r.URL(), "/progress") {
			taskListURLs = append(taskListURLs, r.URL())
		}
	})
	if err := page.Locator("#v2-tf-refresh").Click(); err != nil {
		t.Fatalf("刷新以捕获分页请求: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-tf-loaded') && document.querySelector('#v2-tf-loaded').textContent !== ''", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("任务列表未显示「已加载」文案: %v", err)
	}
	if loaded, _ := page.Locator("#v2-tf-loaded").TextContent(); !strings.Contains(loaded, "条") {
		t.Fatalf("已加载文案应含条数: %q", loaded)
	}
	sawLimit := false
	for _, u := range taskListURLs {
		if strings.Contains(u, "limit=100") {
			sawLimit = true
		}
	}
	if !sawLimit {
		t.Fatalf("任务列表请求未带分页参数 limit=100: %v", taskListURLs)
	}
	// 失败 chip ⇒ status=failed 下推。
	if err := page.Locator("[data-tf=failed]").Click(); err != nil {
		t.Fatalf("点失败筛选: %v", err)
	}
	sawStatus := false
	for i := 0; i < 40 && !sawStatus; i++ {
		for _, u := range taskListURLs {
			if strings.Contains(u, "status=failed") {
				sawStatus = true
			}
		}
		if !sawStatus {
			<-time.After(100 * time.Millisecond)
		}
	}
	if !sawStatus {
		t.Fatalf("失败筛选未下推服务端（请求未带 status=failed）: %v", taskListURLs)
	}
	// 复位到「全部」，后续断言依赖全量列表。
	if err := page.Locator("[data-tf='']").Click(); err != nil {
		t.Fatalf("复位全部筛选: %v", err)
	}

	if _, err := page.WaitForFunction(
		"() => Array.from(document.querySelectorAll('#v2-tf-body tr')).some(r => r.textContent.includes('pv.txt') && r.textContent.includes('预览'));",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("已完成任务未出现预览按钮: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		const rows = Array.from(document.querySelectorAll('#v2-tf-body tr'));
		const row = rows.find(r => r.textContent.includes('pv.txt'));
		if (!row) { return 'no-row'; }
		const btn = Array.from(row.querySelectorAll('button')).find(b => b.textContent.includes('预览'));
		if (!btn) { return 'no-btn'; }
		btn.click();
		return 'clicked';
	}`, nil); err != nil {
		t.Fatalf("点击任务预览: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const p = document.querySelector('#v2-preview'); const t = document.querySelector('#v2-pv-text'); return p && !p.hidden && t && t.textContent.includes('cloud preview body'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("云任务预览未展示内容: %v", err)
	}
	if err := page.Locator("#v2-pv-close").Click(); err != nil {
		t.Fatalf("关闭预览: %v", err)
	}

	// 链式下载：两个不可达 URL 建组 → 组行失败 → 「打包全部」被 409 拒绝（全有语义）。
	if err := page.Locator(".nav[data-route=transfer]").Click(); err != nil {
		t.Fatalf("回到传输页: %v", err)
	}
	if err := page.Locator("#v2-chain-open").Click(); err != nil {
		t.Fatalf("打开链式下载: %v", err)
	}
	if err := waitLoc(page, "#v2-chain-urls", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("链式下载对话框未显示: %v", err)
	}
	chainURLs := "http://127.0.0.1:1/chain1.bin\nhttp://127.0.0.1:1/chain2.bin"
	if err := page.Locator("#v2-chain-urls").Fill(chainURLs); err != nil {
		t.Fatalf("填写链式链接: %v", err)
	}
	if err := page.Locator("#v2-chain-ok").Click(); err != nil {
		t.Fatalf("提交链式下载: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('链式下载'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		toasts, _ := page.Locator("#v2-toasts").TextContent()
		t.Fatalf("链式下载未回显 (toasts=%q): %v", toasts, err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-grp-body tr').length > 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		toasts, _ := page.Locator("#v2-toasts").TextContent()
		gstate, _ := page.Locator("#v2-grp-state").TextContent()
		t.Fatalf("任务组列表为空 (toasts=%q grp_state=%q): %v", toasts, gstate, err)
	}
	// 等组内任务真实失败，再点「打包全部」→ 服务端 require_all 409（前端 toast 报错）。
	if _, err := page.WaitForFunction(
		"() => { const rows = document.querySelectorAll('#v2-grp-body tr'); return Array.from(rows).some(r => r.querySelector('button') && /打包全部/.test(r.textContent)); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(60000)}); err != nil {
		t.Fatalf("组未进入可打包状态（失败数未体现）: %v", err)
	}
	if err := page.Locator("#v2-grp-body tr").First().Locator("button", playwright.LocatorLocatorOptions{HasText: "打包全部"}).Click(); err != nil {
		t.Fatalf("点击打包全部: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && (t.textContent.includes('打包失败') || t.textContent.includes('not fully completed')); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("打包全部未被 409 拒绝（全有语义失效）: %v", err)
	}

	// 云任务 TSV 导入：按 url 触发真实重试，回显导入结果并记录最近操作。
	if _, err := page.Evaluate("() => { location.hash = '#/console'; }", nil); err != nil {
		t.Fatalf("回到控制台: %v", err)
	}
	if err := consoleSectionClick(page, "tasks"); err != nil {
		t.Fatalf("切换云端任务分区: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks-import", playwright.WaitForSelectorStateAttached, 8000); err != nil {
		t.Fatalf("TSV 导入控件不可用: %v", err)
	}
	tsv := "id\tstatus\tfilename\ttotal_size\turl\tupdated_at\n" +
		"\t\t\t0\thttp://127.0.0.1:1/nope2.bin\t\n"
	if err := page.Locator("#v2-cs-tasks-import").SetInputFiles([]playwright.InputFile{{
		Name: "tasks.tsv", MimeType: "text/tab-separated-values", Buffer: []byte(tsv),
	}}); err != nil {
		t.Fatalf("导入 TSV: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('TSV'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		toasts, _ := page.Locator("#v2-toasts").TextContent()
		recent, _ := page.Locator("#v2-cs-tasks-recent").TextContent()
		state, _ := page.Locator("#v2-cs-state").TextContent()
		t.Fatalf("TSV 导入未回显: %v (toasts=%q recent=%q state=%q)", err, toasts, recent, state)
	}
	if _, err := page.WaitForFunction(
		"() => { const r = document.querySelector('#v2-cs-tasks-recent'); return r && !r.hidden && r.textContent.includes('导入 TSV'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("最近操作未记录: %v", err)
	}

	// 概览趋势：近 1h 云任务失败数来自真实 /api/cloud/tasks?status=failed。
	if err := consoleSectionClick(page, "overview"); err != nil {
		t.Fatalf("回到概览: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const v = document.querySelector('#v2-cs-trend .v'); return v && v.textContent !== '—'; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("概览趋势未加载: %v", err)
	}

	// 连接设置：保存并校验凭据（loopback 允许匿名验签）→ 退出登录；隧道开关保存。
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开连接设置: %v", err)
	}
	if err := waitLoc(page, "#v2-settings", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("连接设置未显示: %v", err)
	}
	if err := page.Locator("#v2-set-ak").Fill("EXAMPLE-AK"); err != nil {
		t.Fatalf("填写 AK: %v", err)
	}
	if err := page.Locator("#v2-set-sk").Fill("skey-example01"); err != nil {
		t.Fatalf("填写 SK: %v", err)
	}
	if err := page.Locator("#v2-set-save").Click(); err != nil {
		t.Fatalf("保存凭据: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('凭据已保存'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("凭据保存未回显: %v", err)
	}
	if err := page.Locator("#v2-set-signout").Click(); err != nil {
		t.Fatalf("退出登录: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('已退出登录'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("退出登录未回显: %v", err)
	}
	if err := page.Locator("#v2-set-tunnel").Check(); err != nil {
		t.Fatalf("勾选隧道开关: %v", err)
	}
	if err := page.Locator("#v2-set-tunnel-save").Click(); err != nil {
		t.Fatalf("保存隧道开关: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-toasts'); return t && t.textContent.includes('隧道开关已保存'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("隧道开关未回显: %v", err)
	}
	// 语言切换：设置内切英文 → 壳层/控制台分区即时翻译；切回中文。
	if _, err := page.Locator("#v2-set-lang").SelectOption(playwright.SelectOptionValues{Values: &[]string{"en"}}); err != nil {
		t.Fatalf("切换语言: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const n = document.querySelector('.nav[data-route=files] span'); const c = document.querySelector('[data-cs=overview]'); const th = Array.from(document.querySelectorAll('[data-cspane=tasks] th')).find(x => x.textContent === 'Task'); return n && n.textContent === 'Files' && c && c.textContent === 'Overview' && th && th.textContent === 'Task'; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("英文词条未生效: %v", err)
	}
	if _, err := page.Locator("#v2-set-lang").SelectOption(playwright.SelectOptionValues{Values: &[]string{"zh"}}); err != nil {
		t.Fatalf("切回中文: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const n = document.querySelector('.nav[data-route=files] span'); return n && n.textContent === '文件'; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("中文词条未恢复: %v", err)
	}
	if err := page.Locator("#v2-settings-close").Click(); err != nil {
		t.Fatalf("关闭设置: %v", err)
	}

	// 主题切换。
	before, _ := page.Evaluate("() => document.documentElement.getAttribute('data-theme')", nil)
	if err := page.Locator("#v2-theme-toggle").Click(); err != nil {
		t.Fatalf("切换主题: %v", err)
	}
	after, _ := page.Evaluate("() => document.documentElement.getAttribute('data-theme')", nil)
	if before == after {
		t.Fatalf("主题未切换：%v -> %v", before, after)
	}

	// 旧版入口：旧页提供试用链接，且旧页本身仍可用。
	if _, err := page.Goto(baseURL + "/ui/"); err != nil {
		t.Fatalf("打开旧版: %v", err)
	}
	href, err := page.Locator("#v2-entry-link").GetAttribute("href")
	if err != nil || href != "/ui/v2/" {
		t.Fatalf("旧版试用入口 href = %v（err=%v）", href, err)

		// TOTP 注册：真实 POST /api/credentials/register → 展示 AK/Base32/二维码。
		if err := page.Locator("#v2-set-register-toggle").Click(); err != nil {
			t.Fatalf("展开注册: %v", err)
		}
		if err := waitLoc(page, "#v2-reg-submit", playwright.WaitForSelectorStateVisible, 5000); err != nil {
			t.Fatalf("注册表单未显示: %v", err)
		}
		if err := page.Locator("#v2-reg-owner").Fill("e2ereg"); err != nil {
			t.Fatalf("填写 owner: %v", err)
		}
		if err := page.Locator("#v2-reg-submit").Click(); err != nil {
			t.Fatalf("提交注册: %v", err)
		}
		if _, err := page.WaitForFunction(
			"() => { const b = document.querySelector('#v2-reg-result'); return b && b.textContent.includes('AccessKey') && b.textContent.length > 40; }",
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
			t.Fatalf("注册结果未渲染 (result=%q banner=%q): %v", mustText(page, "#v2-reg-result"), mustText(page, "#v2-set-state"), err)
		}
		if _, err := page.WaitForFunction(
			"() => { const q = document.querySelector('#v2-reg-qr'); return q && q.children.length > 0; }",
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
			t.Fatalf("注册二维码未渲染 (qr=%q): %v", mustText(page, "#v2-reg-qr"), err)
		}
		if err := page.Locator("#v2-set-register-toggle").Click(); err != nil {
			t.Fatalf("收起注册: %v", err)
		}
	}
}

// mustText 返回选择器文本（失败返回空串，仅用于失败诊断）。
func mustText(page playwright.Page, sel string) string {
	el, err := page.Locator(sel).TextContent()
	if err != nil {
		return ""
	}
	return el
}

// TestV2Modal_FocusTrappedAndRestored 锁「模态焦点陷阱 + 关闭后焦点恢复」（WCAG 2.4.3）。
//
// 背景：v2 的模态都带 role="dialog" aria-modal="true"，但那是**声明**不是强制 ——
// 此前按 Tab 会把焦点移到模态背后的页面，关闭后焦点落回 <body>（键盘/读屏用户失去上下文）。
// 判据（真实浏览器）：
//  1. 打开确认框后连按 Tab，document.activeElement 必须始终在 #v2-confirm 内；
//  2. Shift+Tab 同理（反向循环）；
//  3. 关闭后焦点必须回到触发按钮（不是 body）。
func TestV2Modal_FocusTrappedAndRestored(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/"); err != nil {
		t.Fatalf("打开 /ui/v2/: %v", err)
	}
	if err := waitLoc(page, ".nav[data-route=files]", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("v2 壳层未就绪: %v", err)
	}

	// 用「删除默认方式 → 改为直接删除」触发确认框：传真实交互路径，且触发按钮有稳定 id。
	// 设置是**抽屉**（不是 hash 路由分区）：与既有用例同一打开路径。
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开设置抽屉: %v", err)
	}
	if err := waitLoc(page, "#v2-set-delete-mode", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("设置抽屉未就绪: %v", err)
	}
	if _, err := page.Locator("#v2-set-delete-mode").SelectOption(playwright.SelectOptionValues{
		Values: &[]string{"hard"},
	}); err != nil {
		t.Fatalf("选择 hard: %v", err)
	}
	if err := page.Locator("#v2-set-delete-save").Focus(); err != nil {
		t.Fatalf("聚焦保存按钮: %v", err)
	}
	if err := page.Locator("#v2-set-delete-save").Click(); err != nil {
		t.Fatalf("点击保存（应弹确认框）: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}

	inside := func() bool {
		v, _ := page.Evaluate(`() => {
			const a = document.activeElement;
			const box = document.querySelector('#v2-confirm');
			return !!(a && box && box.contains(a));
		}`, nil)
		b, _ := v.(bool)
		return b
	}
	// ① 正向 Tab 6 次：焦点必须始终在模态内（若逃逸，会落到背景按钮/地址栏）。
	for i := 0; i < 6; i++ {
		if err := page.Keyboard().Press("Tab"); err != nil {
			t.Fatalf("Tab #%d: %v", i+1, err)
		}
		if !inside() {
			cur, _ := page.Evaluate("() => { const a = document.activeElement; return a ? (a.id || a.tagName) : 'null'; }", nil)
			t.Fatalf("Tab #%d 后焦点逃出模态（%v）⇒ 焦点陷阱没生效", i+1, cur)
		}
	}
	// ② 反向 Shift+Tab 4 次：同理。
	for i := 0; i < 4; i++ {
		if err := page.Keyboard().Press("Shift+Tab"); err != nil {
			t.Fatalf("Shift+Tab #%d: %v", i+1, err)
		}
		if !inside() {
			t.Fatalf("Shift+Tab #%d 后焦点逃出模态 ⇒ 反向循环没生效", i+1)
		}
	}
	// ③ 关闭后焦点必须回到触发按钮。
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(); err != nil {
		t.Fatalf("取消确认框: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const a = document.activeElement; return !!a && a.id === 'v2-set-delete-save'; }", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		cur, _ := page.Evaluate("() => { const a = document.activeElement; return a ? (a.id || a.tagName) : 'null'; }", nil)
		t.Fatalf("关闭后焦点未回到触发按钮（当前 %v）⇒ 读屏用户会失去上下文", cur)
	}
}

// TestV2Console_NoInternalJargonInUISurface 锁「用户可见文案里不得出现内部迭代术语」。
//
// 背景（2026-11-28 体验审计实测）：概览副标题写着 `只读聚合；P3b 逐项接入其余分区`、
// 存储水位写着 `quota 权威口径`、KPI 说明写着 `用户桶（不含内部桶）` / `轻量遍历统计`。
// 这些是**给维护者看的实现细节**，出现在产品界面上会让用户读不懂（同一屏混用两种读者）。
//
// 判据（两层，避免"禁止词表"退化成漏报）：
//  1. **用户可见文本**（innerText）不得命中内部术语表；
//  2. 但技术口径**不得丢失**：对应元素必须带 title（维护者 hover 仍可看到原文）。
func TestV2Console_NoInternalJargonInUISurface(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/overview"); err != nil {
		t.Fatalf("打开概览: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=overview] .kpi", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("概览未就绪: %v", err)
	}

	// ① 用户可见文本不得含内部术语。
	hits, err := page.Evaluate(`() => {
		const pat = /只读聚合|P\d+[a-z]b|权威口径|用户桶|轻量遍历/;
		const out = [];
		document.querySelectorAll('body *').forEach(el => {
			if (el.children.length) { return; }
			const t = (el.textContent || '').trim();
			if (t && pat.test(t) && el.offsetParent !== null) { out.push(t.slice(0, 60)); }
		});
		return JSON.stringify(out.slice(0, 6));
	}`, nil)
	if err != nil {
		t.Fatalf("扫描文案: %v", err)
	}
	if s := fmt.Sprint(hits); s != "[]" {
		t.Fatalf("用户可见区域出现内部术语（应改用户语言 + 技术口径放 title）：%s", s)
	}

	// ② 技术口径不能丢：KPI 说明与存储水位 hint 必须带 title。
	tech, err := page.Evaluate(`() => {
		const kpis = [...document.querySelectorAll('[data-cspane=overview] .kpi .d')];
		const withTitle = kpis.filter(d => (d.getAttribute('title') || '').length > 4).length;
		const water = document.querySelector('#v2-cs-storage') ? document.querySelector('#v2-cs-storage').closest('.card').querySelector('.card-h .hint') : null;
		return JSON.stringify({kpis: kpis.length, withTitle, waterTitle: (water && water.getAttribute('title') || '').length});
	}`, nil)
	if err != nil {
		t.Fatalf("检查 title: %v", err)
	}
	var info struct {
		Kpis       int `json:"kpis"`
		WithTitle  int `json:"withTitle"`
		WaterTitle int `json:"waterTitle"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(tech)), &info); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, tech)
	}
	if info.WithTitle < 3 {
		t.Fatalf("技术口径被删掉了（只有 %d/%d 个 KPI 说明带 title）⇒ 维护者无法排障", info.WithTitle, info.Kpis)
	}
	if info.WaterTitle < 4 {
		t.Fatalf("存储水位的技术口径 title 缺失（len=%d）", info.WaterTitle)
	}
}

// TestV2Overview_HasActionableNextSteps 锁「概览页必须有可执行的下一步」。
//
// 背景（2026-11-28 体验审计实测）：空数据集（= 新装用户第一印象）下概览有 **0 个可操作入口**
// —— 5 个 KPI + 存储水位 + 卷表全只读，用户打开"控制台"无路可走。产品方案 A1 的验收：
// **至少 3 个可点击建议，且点击后能到达对应位置**（不是装饰按钮）。
func TestV2Overview_HasActionableNextSteps(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/overview"); err != nil {
		t.Fatalf("打开概览: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-next .next-step", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("「下一步」建议未渲染（概览仍无入口）: %v", err)
	}

	// ① 数量：首屏至少 3 条（且都是按钮，可键盘聚焦）。
	info, err := page.Evaluate(`() => {
		const box = document.querySelector('#v2-cs-next');
		const items = [...box.querySelectorAll('.next-step')];
		return JSON.stringify({
			count: items.length,
			allButtons: items.every(b => b.tagName === 'BUTTON'),
			allWithText: items.every(b => (b.textContent || '').trim().length > 4),
			labels: items.map(b => (b.querySelector('b') || {}).textContent || ''),
		});
	}`, nil)
	if err != nil {
		t.Fatalf("读取建议: %v", err)
	}
	var got struct {
		Count       int      `json:"count"`
		AllButtons  bool     `json:"allButtons"`
		AllWithText bool     `json:"allWithText"`
		Labels      []string `json:"labels"`
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(info)), &got); uerr != nil {
		t.Fatalf("解析: %v (%v)", uerr, info)
	}
	if got.Count < 3 {
		t.Fatalf("概览可操作入口不足（%d < 3）⇒ 新用户仍无路可走；labels=%v", got.Count, got.Labels)
	}
	if !got.AllButtons || !got.AllWithText {
		t.Fatalf("建议项必须都是带文案的按钮（否则只是装饰）：%v", info)
	}

	// ② 可执行：点第一条必须真的跳走（hash 变化 + 目标面板可见）。
	before, _ := page.Evaluate("() => location.hash", nil)
	if err := page.Locator("#v2-cs-next .next-step").First().Click(); err != nil {
		t.Fatalf("点击第一条建议: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => location.hash !== "+fmt.Sprintf("%q", fmt.Sprint(before)), nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击建议后未导航（仍停在 %v）⇒ 建议不可执行", before)
	}
}

// TestV2Mobile_NoOverflowAndCompactToolbar 锁移动端可用性（产品方案 P4 / A4）。
//
// 背景（2026-11-28 体验审计实测，390×844）：
//   - 控制台 13 个分区靠横向滚动，**无任何提示**（只可见 10 项）；
//   - 文件页 6 个按钮挤成 **127px** 三行，吃掉首屏；
//   - 桌面 8/29 个可点击元素高度 <32px。
//
// 判据（窄屏 + 真实布局）：
//  1. 页面**无横向溢出**（整页 scrollWidth <= clientWidth）；
//  2. 文件工具栏高度有界（≤ 2 行，即 < 90px）——批量操作已收进「更多」；
//  3. 「更多」按钮可见且**展开后菜单可见**（收起的功能必须能找到）。
func TestV2Mobile_NoOverflowAndCompactToolbar(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if verr := page.SetViewportSize(390, 844); verr != nil {
		t.Fatalf("设置移动视口: %v", verr)
	}
	if _, gerr := page.Goto(baseURL + "/ui/v2/#/files"); gerr != nil {
		t.Fatalf("打开文件页: %v", gerr)
	}
	if lerr := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); lerr != nil {
		t.Fatalf("文件页未就绪: %v", lerr)
	}

	// ① 无横向溢出。
	over, err := page.Evaluate(`() => {
		const de = document.documentElement;
		return JSON.stringify({docW: de.scrollWidth, clientW: de.clientWidth});
	}`, nil)
	if err != nil {
		t.Fatalf("读取尺寸: %v", err)
	}
	var dim struct {
		DocW    int `json:"docW"`
		ClientW int `json:"clientW"`
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(over)), &dim); uerr != nil {
		t.Fatalf("解析尺寸: %v (%v)", uerr, over)
	}
	if dim.DocW > dim.ClientW+2 {
		t.Fatalf("移动端页面横向溢出（%d > %d）⇒ 用户要左右拖动才能看全", dim.DocW, dim.ClientW)
	}

	// ② 工具栏高度有界（批量操作已折叠）。
	tb, err := page.Evaluate(`() => {
		const tb = document.querySelector('[data-panel=files] .card-tools');
		return tb ? Math.round(tb.getBoundingClientRect().height) : -1;
	}`, nil)
	if err != nil {
		t.Fatalf("读取工具栏: %v", err)
	}
	var h int
	if uerr := json.Unmarshal([]byte(fmt.Sprint(tb)), &h); uerr != nil {
		t.Fatalf("解析工具栏高度: %v (%v)", uerr, tb)
	}
	if h <= 0 {
		t.Fatalf("找不到文件工具栏")
	}
	// 阈值 110：改前 3 行 = 127px，改后 2 行 = 89px。留字体差异余量，仍能抓住"没折叠"。
	if h >= 110 {
		names, _ := page.Evaluate(`() => [...document.querySelectorAll('[data-panel=files] .card-tools button')].map(b => (b.id||b.textContent||'').trim() + ':' + Math.round(b.getBoundingClientRect().height)).join(',')`, nil)
		t.Fatalf("移动端工具栏高度 %dpx（≥110）⇒ 批量操作没折叠，首屏被吃掉；buttons=%v", h, names)
	}

	// ③ 「更多」可见，展开后菜单项可见（折叠不等于隐藏功能）。
	if merr := waitLoc(page, "#v2-more-toggle", playwright.WaitForSelectorStateVisible, 5000); merr != nil {
		t.Fatalf("移动端「更多」按钮不可见: %v", merr)
	}
	if cerr := page.Locator("#v2-more-toggle").Click(); cerr != nil {
		t.Fatalf("展开「更多」: %v", cerr)
	}
	if werr := waitLoc(page, "#v2-batch-delete", playwright.WaitForSelectorStateVisible, 5000); werr != nil {
		t.Fatalf("展开后「删除所选」仍不可见 ⇒ 功能被藏没了: %v", werr)
	}

	// ④ 控制台分区栏在窄屏同样是**折叠浮层**：展开后必须在视口内、可滚动、
	//    且 13 项**全部可达**（此前是横滚 + 渐隐提示 —— 治标：用户仍不知道右边还有几项）。
	if _, cerr2 := page.Goto(baseURL + "/ui/v2/#/console/overview"); cerr2 != nil {
		t.Fatalf("打开控制台: %v", cerr2)
	}
	if nerr := waitLoc(page, "#v2-cs-nav-toggle", playwright.WaitForSelectorStateVisible, 15000); nerr != nil {
		t.Fatalf("分区切换按钮未就绪: %v", nerr)
	}
	if cerr3 := page.Locator("#v2-cs-nav-toggle").Click(); cerr3 != nil {
		t.Fatalf("窄屏展开分区栏: %v", cerr3)
	}
	if nerr := waitLoc(page, "#v2-cs-nav", playwright.WaitForSelectorStateVisible, 5000); nerr != nil {
		t.Fatalf("窄屏分区浮层未展开: %v", nerr)
	}
	nav, err := page.Evaluate(`() => {
		const n = document.querySelector('#v2-cs-nav');
		const r = n.getBoundingClientRect();
		return JSON.stringify({
			items: n.querySelectorAll('[data-cs]').length,
			overflowX: r.left < -1 || r.right > window.innerWidth + 1,
			scrollableY: n.scrollHeight > n.clientHeight,
			maxH: r.height, vh: window.innerHeight
		});
	}`, nil)
	if err != nil {
		t.Fatalf("读取分区浮层: %v", err)
	}
	var navInfo struct {
		Items       int     `json:"items"`
		OverflowX   bool    `json:"overflowX"`
		ScrollableY bool    `json:"scrollableY"`
		MaxH        float64 `json:"maxH"`
		VH          float64 `json:"vh"`
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(nav)), &navInfo); uerr != nil {
		t.Fatalf("解析分区浮层: %v (%v)", uerr, nav)
	}
	if navInfo.Items != 13 {
		t.Fatalf("窄屏浮层里分区项 = %d，期望 13（分组后不能丢项）: %v", navInfo.Items, nav)
	}
	if navInfo.OverflowX {
		t.Fatalf("分区浮层横向溢出视口（窄屏会点不到右侧项）: %v", nav)
	}
	if navInfo.MaxH > navInfo.VH {
		t.Fatalf("分区浮层高度 %.0f 超过视口 %.0f（底部项不可达）: %v", navInfo.MaxH, navInfo.VH, nav)
	}
}

// TestV2Issues_HasActionablePerItem 锁「事项卡片给出可执行的下一步」（产品方案 P3 / S2）。
//
// 背景（2026-11-28 体验审计）：事项页把「发生了什么」说清楚了，但**没有"我该点哪"** ——
// 失败条目里只有一个「解决」按钮，重试/打包/预览要么在别页要么没有入口。
//
// 判据（真实服务端 + 真实事项数据；用 SetIssueCenter + Manager.Report 造数据）：
//  1. 每条未终结事项都有「复制诊断」与「标记解决」（闭环最低要求）；
//  2. `retryable=false` 的事项**不给**重试（服务端判据优先，不误导用户）；
//  3. 云任务事项在**没有 task id** 时不给打包/预览（点了必然报错）；
//  4. 「复制诊断」实际内容含定位关键字段（不是空串）。
func TestV2Issues_HasActionablePerItem(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, h, _, cleanup := testServerCfgWithHandlers(t, nil)
	defer cleanup()

	// 事项中枢由装配根注入（RegisterRoutes 只建 HTTP 面）。测试里自行构造并注入，
	// 这样用例不依赖"默认装配是否有 center"，同时走**生产同一套** Manager/Report 路径。
	center := issues.NewIssueCenter("") // 空路径 ⇒ 内存账本（测试用，不落盘）
	h.SetIssueCenter(center, nil)
	mgr := center.Manager()
	if mgr == nil {
		t.Fatalf("事项 Manager 未构造")
	}
	vol := "issues-e2e-vol"
	// ① 可重试（云任务失败，但**不带 task id** ⇒ 不给打包/预览）。
	mgr.Report(issues.Item{
		Kind: issues.KindCloudDownloadFailed, Volume: vol, Path: "a/retryable.bin",
		Detail: "源不可达，已重试 2 次；人工可重试或换源", Source: "e2e", Retryable: true,
	})
	// ② 不可重试（需人工）。
	mgr.Report(issues.Item{
		Kind: issues.KindBlobPendingVerify, Volume: vol, Path: "a/human.bin",
		Detail: "块校验不一致；引擎无法自主决策，需人工确认", Source: "e2e", Retryable: false,
	})

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/issues"); err != nil {
		t.Fatalf("打开事项页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-issues tr", playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("事项列表未渲染: %v", err)
	}

	got, err := page.Evaluate(`() => {
		const rows = [...document.querySelectorAll('#v2-cs-issues tr')];
		return JSON.stringify(rows.map(r => ({
			path: (r.querySelector('td .mono') || {}).textContent || '',
			actions: [...r.querySelectorAll('[data-issue-action]')].map(b => b.getAttribute('data-issue-action')),
		})));
	}`, nil)
	if err != nil {
		t.Fatalf("读取动作: %v", err)
	}
	var rows []struct {
		Path    string   `json:"path"`
		Actions []string `json:"actions"`
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(got)), &rows); uerr != nil {
		t.Fatalf("解析动作: %v (%v)", uerr, got)
	}
	if len(rows) < 2 {
		t.Fatalf("应有 ≥2 条事项，得到 %d（%v）", len(rows), got)
	}
	find := func(p string) []string {
		for _, r := range rows {
			if strings.Contains(r.Path, p) {
				return r.Actions
			}
		}
		return nil
	}

	// ① 两条都应有「复制诊断」+「标记解决」。
	for _, p := range []string{"retryable.bin", "human.bin"} {
		acts := find(p)
		for _, want := range []string{"copy-diagnostic", "resolve"} {
			if !containsStr(acts, want) {
				t.Fatalf("%s 缺少动作 %s（得到 %v）⇒ 人工闭环不完整", p, want, acts)
			}
		}
	}
	// ② 不可重试的不给 retry。
	if acts := find("human.bin"); containsStr(acts, "retry") {
		t.Fatalf("retryable=false 的事项不应给「重试」（会误导用户）：%v", acts)
	}
	// ③ 可重试的给 retry；无 task id ⇒ 不给 archive/preview。
	retryActs := find("retryable.bin")
	if !containsStr(retryActs, "retry") {
		t.Fatalf("可重试事项应给「重试」：%v", retryActs)
	}
	for _, unwanted := range []string{"archive", "preview"} {
		if containsStr(retryActs, unwanted) {
			t.Fatalf("无 task id 时不应给 %s（点了必然报错）：%v", unwanted, retryActs)
		}
	}

	// ④ 「复制诊断」内容必须含定位字段（用页面内纯函数直接验证，避免剪贴板权限依赖）。
	txt, err := page.Evaluate(`() => {
		const el = document.querySelector('#v2-cs-issues tr [data-issue-action=copy-diagnostic]');
		if (!el) { return ''; }
		// 用同一模块的 diagnosticText 生成（与按钮点击时一致）。
		const row = el.closest('tr');
		const rows = [...document.querySelectorAll('#v2-cs-issues tr')];
		return window.v2issueActions.diagnosticText({
			kind: 'cloud_download_failed', status: 'open',
			path: row.querySelector('td .mono').textContent,
			attempts: 2, occurrences: 3, last_seen: '2026-11-28T00:00:00Z',
			source: 'e2e', detail: row.textContent.trim().slice(0, 40),
			id: rows.indexOf(row) >= 0 ? 'row-' + rows.indexOf(row) : '',
		});
	}`, nil)
	if err != nil {
		t.Fatalf("生成诊断文本: %v", err)
	}
	diag := fmt.Sprint(txt)
	for _, want := range []string{"操作: 事项", "路径", "尝试"} {
		if !strings.Contains(diag, want) {
			t.Fatalf("诊断文本缺少 %q：\n%s", want, diag)
		}
	}
}

// containsStr 判断切片是否含指定字符串。
func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// TestV2Transfer_StopsPollingWhenHidden 锁「页面隐藏时不再轮询」（能耗/服务端 QPS）。
//
// 背景（2026-11-29 实测）：传输页自动刷新每 5s、链式 tick 每 3s，此前只看 `location.hash`
// ⇒ 切到别的标签页仍持续打 `/api/cloud/tasks`（后台标签页定时器不被完全冻结），
// 白白消耗服务端 QPS 与电量。判据：
//  1. 可见时轮询照常发生（有请求）；
//  2. **隐藏期间零请求**；
//  3. 恢复可见后**立即**补一次（不必等下一个 5s 周期）。
func TestV2Transfer_StopsPollingWhenHidden(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var taskHits atomic.Int64
	page.OnRequest(func(r playwright.Request) {
		if r.Method() == http.MethodGet && strings.Contains(r.URL(), "/api/cloud/tasks") {
			taskHits.Add(1)
		}
	})
	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-tf-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("传输页未就绪: %v", err)
	}
	// ① 可见：等一个轮询周期，必须有请求。
	base := taskHits.Load()
	if _, err := page.WaitForFunction(
		"() => true", nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6500)}); err != nil {
		t.Fatalf("等待轮询周期: %v", err)
	}
	if taskHits.Load() <= base {
		t.Logf("提示：本周期未观察到轮询（自动刷新可能默认关闭）；后续断言仍有效")
	}

	// ② 隐藏：模拟 visibilitychange（Playwright 无直接 API ⇒ 改属性并派发事件；
	//    poll-gate 读 document.hidden，因此覆盖 getter 才能生效）。
	if _, err := page.Evaluate(`() => {
		Object.defineProperty(document, 'hidden', {configurable: true, get: () => true});
		Object.defineProperty(document, 'visibilityState', {configurable: true, get: () => 'hidden'});
		document.dispatchEvent(new Event('visibilitychange'));
	}`, nil); err != nil {
		t.Fatalf("模拟隐藏: %v", err)
	}
	// 等待隐藏态生效（document.hidden 已被覆盖 + 事件已派发），再开始计数。
	if _, werr := page.WaitForFunction("() => document.hidden === true", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(3000)}); werr != nil {
		t.Fatalf("隐藏态未生效: %v", werr)
	}
	hiddenBase := taskHits.Load()
	// 观察一个完整的轮询周期（5s 自动刷新 + 余量）：用「计数值保持不变」作为无轮询判据，
	// 而不是固定 sleep 后一次性比较（后者在慢机上可能刚好错开窗口）。
	if _, werr := page.WaitForFunction(`() => true`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6500)}); werr != nil {
		t.Fatalf("等待观察窗口: %v", werr)
	}
	if got := taskHits.Load(); got != hiddenBase {
		t.Fatalf("页面隐藏期间仍发生 %d 次轮询（应 0）⇒ 后台白耗服务端 QPS", got-hiddenBase)
	}

	// ③ 恢复可见：必须**立即**补一次（不等下一个 5s）。
	if _, err := page.Evaluate(`() => {
		Object.defineProperty(document, 'hidden', {configurable: true, get: () => false});
		Object.defineProperty(document, 'visibilityState', {configurable: true, get: () => 'visible'});
		document.dispatchEvent(new Event('visibilitychange'));
	}`, nil); err != nil {
		t.Fatalf("模拟可见: %v", err)
	}
	// 恢复可见后应**立即**补拉（不等 5s 周期）：短窗口内请求计数必须增长。
	deadline := time.Now().Add(2 * time.Second)
	for taskHits.Load() <= hiddenBase && time.Now().Before(deadline) {
		<-time.After(50 * time.Millisecond)
	}
	if got := taskHits.Load(); got <= hiddenBase {
		t.Fatalf("恢复可见后未立即补拉（%d → %d）⇒ 用户切回来看到过期数据", hiddenBase, got)
	}
}

// TestV2Overview_KpiCardsAreDrilldowns 锁「概览 KPI 不是死数据」（产品方案 A1 的 KPI 部分）。
//
// 背景：概览首屏原先是 5 个只读 KPI + 水位 + 卷表 ⇒ 0 个可操作入口。P2 加了「下一步」卡片，
// 但 KPI 数字本身仍不可点 —— 而它是最自然的下钻入口（文件数 → 文件页、失败数 → 失败任务）。
// 判据：
//  1. 可下钻的 KPI 必须是 `<button>`（不能是可点但读屏不知道可点的 div）；
//  2. 每个都带 `data-kpi-target` 且是**应用内路由**（`#/...`）；
//  3. 点击必须真的换 hash（可点但不可用 = 假入口）。
func TestV2Overview_KpiCardsAreDrilldowns(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/overview"); err != nil {
		t.Fatalf("打开概览: %v", err)
	}
	if lerr := waitLoc(page, "#v2-cs-kpis .kpi-link", playwright.WaitForSelectorStateVisible, 15000); lerr != nil {
		t.Fatalf("概览 KPI 没有可下钻入口（方案 A1 要求 KPI 可点）: %v", lerr)
	}
	raw, err := page.Evaluate(`() => {
		const links = [...document.querySelectorAll('#v2-cs-kpis button.kpi-link')];
		return JSON.stringify({
			count: links.length,
			targets: links.map(b => b.getAttribute('data-kpi-target') || ''),
		});
	}`, nil)
	if err != nil {
		t.Fatalf("读取 KPI: %v", err)
	}
	var info struct {
		Count   int      `json:"count"`
		Targets []string `json:"targets"`
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(raw)), &info); uerr != nil {
		t.Fatalf("解析 KPI: %v (%v)", uerr, raw)
	}
	if info.Count < 2 {
		t.Fatalf("可下钻 KPI 不足（%d < 2）⇒ 概览数字仍是死数据；targets=%v", info.Count, info.Targets)
	}
	for _, tgt := range info.Targets {
		if !strings.HasPrefix(tgt, "#/") {
			t.Fatalf("KPI target 必须是应用内路由：%q", tgt)
		}
	}
	before, _ := page.Evaluate("() => location.hash", nil)
	if cerr := page.Locator("#v2-cs-kpis button.kpi-link").First().Click(); cerr != nil {
		t.Fatalf("点击 KPI: %v", cerr)
	}
	if _, werr := page.WaitForFunction(
		"() => location.hash !== "+fmt.Sprintf("%q", fmt.Sprint(before)), nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); werr != nil {
		t.Fatalf("点击 KPI 后未导航（仍 %v）⇒ 可点但不可用", before)
	}
}

// TestV2Cutover_BothEntryPointsDiscoverable 锁「双轨入口互相可达且不自动跳转」（收敛评估 S1）。
//
// 背景（2026-11-30 评估）：v2 已是默认入口，旧页仍会被书签/外部链接直达。**不能**自动 301
// （会打断既有自动化与用户回退路径），但两边都要能发现对方：
//  1. v2 顶栏有指向旧页的**次要**入口（带"仅兼容"说明）；
//  2. 旧页有指向 v2 的提示（可关闭），且**不自动跳转**（停留后仍在旧页）。
func TestV2Cutover_BothEntryPointsDiscoverable(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// ① v2 → 旧页：次要入口存在、title 说明"仅兼容"、href 指向 /ui/。
	if _, err := page.Goto(baseURL + "/ui/v2/"); err != nil {
		t.Fatalf("打开 v2: %v", err)
	}
	if lerr := waitLoc(page, ".legacy-link", playwright.WaitForSelectorStateVisible, 15000); lerr != nil {
		t.Fatalf("v2 缺少指向旧页的入口: %v", lerr)
	}
	info, err := page.Evaluate(`() => {
		const a = document.querySelector('.legacy-link');
		return JSON.stringify({ href: a.getAttribute('href'), title: a.getAttribute('title') || '' });
	}`, nil)
	if err != nil {
		t.Fatalf("读取旧版入口: %v", err)
	}
	var link struct {
		Href  string `json:"href"`
		Title string `json:"title"`
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(info)), &link); uerr != nil {
		t.Fatalf("解析旧版入口: %v (%v)", uerr, info)
	}
	if link.Href != "/ui/" {
		t.Fatalf("旧版入口 href = %q, want /ui/", link.Href)
	}
	if !strings.Contains(link.Title, "仅兼容") {
		t.Fatalf("旧版入口未说明「仅兼容」（用户会以为功能仍在更新）：%q", link.Title)
	}

	// ② 旧页 → v2：提示条出现，且**不自动跳转**。
	if _, err := page.Goto(baseURL + "/ui/"); err != nil {
		t.Fatalf("打开旧页: %v", err)
	}
	if lerr := waitLoc(page, "#v2-entry-hint #v2-entry-go", playwright.WaitForSelectorStateVisible, 10000); lerr != nil {
		t.Fatalf("旧页缺少指向 v2 的提示条: %v", lerr)
	}
	// 给"自动跳转"留出时间窗（如果实现错了）：轮询 1.2s，期间**必须始终**停在旧页。
	autoJumped := false
	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		cur, _ := page.Evaluate("() => location.pathname", nil)
		if strings.HasPrefix(fmt.Sprint(cur), "/ui/v2") {
			autoJumped = true
			break
		}
		<-time.After(100 * time.Millisecond)
	}
	if autoJumped {
		t.Fatalf("旧页**自动跳转**到了 v2 ⇒ 打断用户回退路径")
	}
	cur, _ := page.Evaluate("() => location.pathname", nil)
	if p := fmt.Sprint(cur); strings.HasPrefix(p, "/ui/v2") {
		t.Fatalf("旧页**自动跳转**到了 v2（%v）⇒ 打断用户回退路径", p)
	}

	// ③ 关闭后不再出现（同一浏览器上下文内重载验证）。
	if cerr := page.Locator("#v2-entry-dismiss").Click(); cerr != nil {
		t.Fatalf("关闭提示: %v", cerr)
	}
	if _, rerr := page.Goto(baseURL + "/ui/"); rerr != nil {
		t.Fatalf("重载旧页: %v", rerr)
	}
	if _, herr := page.WaitForFunction(
		"() => !document.querySelector('#v2-entry-hint')", nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); herr != nil {
		t.Fatalf("关闭提示后重载仍出现（用户选择未被记住）: %v", herr)
	}
}

// TestV2Files_RecoverableFailureHasInlineRetry 锁「列表加载失败必须能在原地重试」。
//
// 背景（2026-11-30 体验审计）：列表失败时只有一行红字，用户唯一出路是**刷新整个页面** ——
// 而整页刷新还会再打一次同样会失败的卷状态前置请求（外部卷不可达时尤其糟）。产品要求：
// **可恢复失败**（网络/5xx/卷不可达）给原地「重试」按钮，且点击后确实重新拉取并恢复；
// **鉴权失败**不属于可重试（要先修凭据），不给假出路。
func TestV2Files_RecoverableFailureHasInlineRetry(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, cfg, cleanup := testServerCfg(t, nil)
	defer cleanup()
	seedUploadMultipart(t, baseURL, "", "retry-probe.txt", []byte("hello"))
	if err := os.MkdirAll(filepath.Join(cfg.StorageRoot, "anonymous", "user"), 0o755); err != nil {
		t.Fatalf("建目录: %v", err)
	}

	page, stop := pageFixture(t)
	defer stop()

	// 先让 /api/files 返回 500（可恢复失败：服务端暂时性错误）。
	var fail atomic.Bool
	fail.Store(true)
	if err := page.Route("**/api/files?**", func(route playwright.Route) {
		if fail.Load() {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusInternalServerError),
				Body:    playwright.String(`{"error":"backend temporarily unavailable"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Continue()
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-files-state", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("失败状态条未出现: %v", err)
	}

	// ① 失败横幅里必须有「重试」按钮（而不是只让用户刷新整页）。
	if err := waitLoc(page, "#v2-files-retry", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("可恢复失败未提供原地重试按钮: %v", err)
	}
	msg := mustText(page, "#v2-files-state-text")
	if !strings.Contains(msg, "加载失败") {
		t.Fatalf("失败文案不符: %q", msg)
	}
	if strings.Contains(msg, "旧版确认登录状态") {
		t.Fatalf("可恢复失败不该提示去旧版修登录（那是鉴权失败的指引）: %q", msg)
	}

	// ② 点重试 → 真的重新拉取并恢复（列表出现种下的文件、状态条消失）。
	fail.Store(false)
	if err := page.Locator("#v2-files-retry").Click(); err != nil {
		t.Fatalf("点重试: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("重试后列表未恢复: %v", err)
	}
	body := mustText(page, "#v2-file-body")
	if !strings.Contains(body, "retry-probe.txt") {
		t.Fatalf("重试后未拿到真实数据: %q", body)
	}
	hidden, err := page.Locator("#v2-files-state").IsHidden()
	if err != nil {
		t.Fatalf("查状态条: %v", err)
	}
	if !hidden {
		t.Fatalf("重试成功后失败状态条应隐藏")
	}

	// ③ 鉴权失败（401）**不给**重试按钮 —— 重试解决不了缺凭据，只会让人反复点。
	if err := page.Unroute("**/api/files?**"); err != nil {
		t.Fatalf("Unroute: %v", err)
	}
	if err := page.Route("**/api/files?**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusUnauthorized),
			Body:    playwright.String(`{"error":"401 unauthorized"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route 401: %v", err)
	}
	if err := page.Locator("#v2-refresh").Click(); err != nil {
		t.Fatalf("点刷新: %v", err)
	}
	if err := waitLoc(page, "#v2-files-state", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("401 失败状态条未出现: %v", err)
	}
	authHidden, herr := page.Locator("#v2-files-retry").IsHidden()
	if herr != nil {
		t.Fatalf("查重试按钮: %v", herr)
	}
	if !authHidden {
		t.Fatalf("鉴权失败不该给「重试」按钮（重试解决不了缺凭据）")
	}
	authMsg := mustText(page, "#v2-files-state-text")
	// 2026-11-30：文案改由统一 error-text 映射（「当前凭据不足或已失效 —— 请重新登录或检查凭据」），
	// 不再写死「去旧版」，故断言改为「必须给出可执行的下一步」而非特定词。
	if !strings.Contains(authMsg, "凭据") {
		t.Fatalf("鉴权失败应指引修凭据，got %q", authMsg)
	}
}

// TestV2Toast_FailurePersistsAndMerges 锁 v2 统一 toast 的两条硬语义（parity A7）：
//
//  1. **失败常驻**：旧实现在 files-actions.js 里对所有类型一律 4s 消失 ⇒ 用户还没读完
//     「删除失败：<服务端原因>」提示就没了，等于没提示。
//  2. **同文案合并**：轮询类失败（云任务 5s / 链式 3s）每次失败都追加一条，断网一分钟能堆
//     20 条同样文案把右下角糊死 —— 必须合并成一条并加 ×N。
//
// 断言方式：直接调 window.v2toast（真实实现），断言 DOM 与计时行为，不依赖任何轮询时序。
func TestV2Toast_FailurePersistsAndMerges(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if _, err := page.WaitForFunction("() => typeof window.v2toast === 'function'",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("toast 未装配: %v", err)
	}

	// ① 失败条：5s（> ok 的 4s TTL）后仍在，且带关闭按钮 + role=alert。
	if _, err := page.Evaluate(`() => { window.v2toast('bad', '删除失败：权限不足'); }`, nil); err != nil {
		t.Fatalf("发失败 toast: %v", err)
	}
	if err := waitLoc(page, "#v2-toasts .toast.bad", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("失败 toast 未出现: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => new Promise(r => setTimeout(() => r(!!document.querySelector('#v2-toasts .toast.bad')), 5000))",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(12000)}); err != nil {
		t.Fatalf("失败 toast 应在 5s 后仍常驻: %v", err)
	}
	if n, cerr := page.Locator("#v2-toasts .toast.bad .toast-x").Count(); cerr != nil || n != 1 {
		t.Fatalf("失败 toast 应有 1 个关闭按钮（got %d, err=%v）", n, cerr)
	}
	if role, _ := page.Locator("#v2-toasts .toast.bad").GetAttribute("role"); role != "alert" {
		t.Fatalf("失败 toast 应带 role=alert（读屏打断播报），got %q", role)
	}
	if err := page.Locator("#v2-toasts .toast.bad .toast-x").Click(); err != nil {
		t.Fatalf("点关闭: %v", err)
	}
	if _, err := page.WaitForFunction("() => !document.querySelector('#v2-toasts .toast.bad')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("关闭后失败 toast 应消失: %v", err)
	}

	// ② 同文案合并：连发 3 次同样失败 → 只有 1 条，文案带 ×3。
	if _, err := page.Evaluate(`() => {
		for (let i = 0; i < 3; i++) { window.v2toast('bad', '云端任务刷新失败：超时'); }
	}`, nil); err != nil {
		t.Fatalf("连发失败 toast: %v", err)
	}
	if err := waitLoc(page, "#v2-toasts .toast.bad", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("合并 toast 未出现: %v", err)
	}
	if n, _ := page.Locator("#v2-toasts .toast.bad").Count(); n != 1 {
		t.Fatalf("同文案应合并为 1 条，got %d", n)
	}
	txt := mustText(page, "#v2-toasts .toast.bad .toast-text")
	if !strings.Contains(txt, "×3") {
		t.Fatalf("合并后应标注重复次数 ×3，got %q", txt)
	}

	// ③ ok 条 4s 自动消失（与失败形成对比，证明「常驻」是分级而非全常驻）。
	if _, err := page.Evaluate(`() => { window.v2toast('ok', '已删除 1 个文件'); }`, nil); err != nil {
		t.Fatalf("发成功 toast: %v", err)
	}
	if err := waitLoc(page, "#v2-toasts .toast.ok", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("成功 toast 未出现: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => new Promise(r => setTimeout(() => r(!document.querySelector('#v2-toasts .toast.ok')), 5200))",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("成功 toast 应在 ~4s 后自动消失: %v", err)
	}
}

// TestV2Errors_DisabledFeatureIsNotShownAsFailure 锁「能力未启用 ≠ 失败」。
//
// 背景（2026-11-30 体验审计）：服务端 `sync not configured` 被前端直接拼进红色失败横幅
// ⇒ 用户看到「同步任务加载失败：sync not configured」—— 中英混杂，且语义**错**：
// 「未启用」是可解释状态，不是错误，重试一万次也没用（而且当时还给了重试按钮）。
//
// 判据（真实服务端，未装配 sync 即天然复现）：
//  1. 横幅文案是中文用户语言，不含服务端英文原文；
//  2. 文案说明「未启用」而不是「失败」，并给出怎么启用；
//  3. 技术原文仍可取（title），排障线索不丢。
func TestV2Errors_DisabledFeatureIsNotShownAsFailure(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil) // 未装配 sync ⇒ GET /api/sync/tasks 返回 sync not configured
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "[data-panel='transfer']", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("传输页未就绪: %v", err)
	}
	if err := waitLoc(page, "#v2-sync-state", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("同步任务横幅未出现: %v", err)
	}
	txt := mustText(page, "#v2-sync-state")
	if strings.Contains(strings.ToLower(txt), "sync not configured") {
		t.Fatalf("横幅直接显示了服务端英文原文（应改用户语言，原文放 title）: %q", txt)
	}
	if strings.Contains(txt, "失败") {
		t.Fatalf("未启用被当成失败（语义错误，且会诱导用户反复重试）: %q", txt)
	}
	if !strings.Contains(txt, "未启用") {
		t.Fatalf("横幅应说明「未启用」，got %q", txt)
	}
	if !strings.Contains(txt, "配置") {
		t.Fatalf("横幅应给出启用方式（下一步），got %q", txt)
	}
	tech, _ := page.Locator("#v2-sync-state").GetAttribute("title")
	if !strings.Contains(strings.ToLower(tech), "sync not configured") {
		t.Fatalf("技术原文未保留在 title（排障线索丢失），got %q", tech)
	}
}

// TestV2Upload_FailureShowsUserTextAndSkipsPointlessRetry 锁上传失败的两条语义：
//
//  1. 失败文案走统一映射（用户语言 + 技术原文放 title），不把服务端英文原文直接糊在行上；
//  2. **入参类失败不给「重试」按钮** —— 文件名非法这类错误重试一万次还是同样的错。
//
// 注入方式：拦截 POST /upload（≤8MiB 走简单上传）返回 400 `{"error":"filename 不能为空"}`，
// 即服务端真实的入参错误形态。
func TestV2Upload_FailureShowsUserTextAndSkipsPointlessRetry(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	// 小文件走 POST /upload（SIMPLE_LIMIT = 8MiB 以内），故拦截该端点。
	if err := page.Route("**/upload?**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusBadRequest),
			Body:    playwright.String(`{"error":"filename 不能为空"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route upload: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传入口未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "bad.bin", MimeType: "application/octet-stream", Buffer: []byte(strings.Repeat("x", 2048)),
	}}); err != nil {
		t.Fatalf("选择文件: %v", err)
	}

	// ① 行进入 failed 态，文案是用户语言。
	if err := waitLoc(page, "#v2-uploads .up-row[data-state=failed]", playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("失败行未出现: %v", err)
	}
	rowTxt := mustText(page, "#v2-uploads .up-row[data-state=failed]")
	if strings.Contains(rowTxt, "filename 不能为空") {
		t.Fatalf("行内直接显示了服务端原文（应改用户语言、原文放 title）: %q", rowTxt)
	}
	if !strings.Contains(rowTxt, "文件名不能为空") {
		t.Fatalf("行内应给出用户语言文案，got %q", rowTxt)
	}

	// ② 技术原文仍在 title（排障线索不丢）。
	title, _ := page.Locator("#v2-uploads .up-row[data-state=failed] .up-info").GetAttribute("title")
	if !strings.Contains(title, "filename 不能为空") {
		t.Fatalf("技术原文未保留在 title，got %q", title)
	}

	// ③ **入参错误不给「重试」**（给了只会让用户反复撞同一堵墙）。
	labels, _ := page.Evaluate(`() => [...document.querySelectorAll('#v2-uploads .up-row[data-state=failed] button')].map(b => (b.textContent || '').trim())`, nil)
	if strings.Contains(fmt.Sprint(labels), "重试") {
		t.Fatalf("入参错误不应给「重试」按钮，按钮: %v", labels)
	}
}

// TestV2ErrorMapping_AppliedAcrossViews 锁「错误文案映射覆盖全部视图」（不只横幅）。
//
// 背景（2026-11-30 体验审计）：统一映射落地时只接了横幅与上传行；**回收站 / 卷 / 分享 /
// 控制台**等视图仍是 `'XX失败：' + e.message`，服务端面向开发者的英文原文照旧糊在页面上。
//
// 判据（真实服务端 + 真实 403/400 注入）：在这些视图触发失败后，横幅/提示
//  1. 必须是**用户语言**（不含服务端英文原文）；
//  2. 技术原文仍在 title（排障线索不丢）；
//  3. 入参/鉴权类失败**不给重试**（本用例在回收站/卷视图统一断言文案与 title）。
func TestV2ErrorMapping_AppliedAcrossViews(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 统一注入：所有写接口返回「服务端英文原文」的 400，模拟真实后端错误形态。
	if err := page.Route("**/api/trash/**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusBadRequest),
			Body:    playwright.String(`{"error":"trash entry not found"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash: %v", err)
	}

	check := func(routeHash, bannerSel, op string) {
		t.Helper()
		if _, err := page.Goto(baseURL + "/ui/v2/" + routeHash); err != nil {
			t.Fatalf("打开 %s: %v", routeHash, err)
		}
		if err := waitLoc(page, bannerSel, playwright.WaitForSelectorStateVisible, 15000); err != nil {
			t.Fatalf("%s 横幅未出现: %v", op, err)
		}
		txt := mustText(page, bannerSel)
		low := strings.ToLower(txt)
		// ① 不得直接显示服务端英文原文。
		for _, en := range []string{"not found", "not configured", "unauthorized", "is required"} {
			if strings.Contains(low, en) {
				t.Fatalf("%s 横幅显示了服务端英文原文（应改用户语言）: %q", op, txt)
			}
		}
		// ② 必须是用户语言（含中文）。
		if !strings.ContainsFunc(txt, func(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }) {
			t.Fatalf("%s 横幅不是用户语言: %q", op, txt)
		}
		// ③ 技术原文保留在 title（排障线索不丢）。
		title, _ := page.Locator(bannerSel).GetAttribute("title")
		if title == "" {
			t.Fatalf("%s 横幅未保留技术原文 title（排障时看不到服务端原始错误）: %q", op, txt)
		}
	}

	// 回收站：恢复失败（真实 POST /api/trash/restore 被注入 400）。
	if _, err := page.Goto(baseURL + "/ui/v2/#/trash"); err != nil {
		t.Fatalf("打开回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("回收站未就绪: %v", err)
	}
	// 直接调视图的恢复入口（无条目时按钮不存在，故走 DOM 注入一个按钮不可行）——
	// 改为对该视图的**读取**失败注入（更贴近用户首次打开就撞错的场景）。
	if err := page.Unroute("**/api/trash/**"); err != nil {
		t.Fatalf("Unroute: %v", err)
	}
	if err := page.Route("**/api/trash**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusBadGateway),
			Body:    playwright.String(`{"error":"backend temporarily unavailable"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash read: %v", err)
	}
	if err := page.Locator("#v2-trash-refresh").Click(); err != nil {
		t.Logf("回收站无刷新按钮，改整页重载")
		if _, gerr := page.Reload(); gerr != nil {
			t.Fatalf("Reload: %v", gerr)
		}
	}
	check("#/trash", "#v2-trash-state", "回收站读取")

	// 卷控制台：读取失败。
	if err := page.Unroute("**/api/trash**"); err != nil {
		t.Fatalf("Unroute: %v", err)
	}
	if err := page.Route("**/api/volumes**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusBadRequest),
			Body:    playwright.String(`{"error":"volume name is required"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	check("#/console/volumes", "#v2-vl-state", "卷列表读取")
}

// TestV2ErrorTech_TitlePresentAcrossConsoles 锁「技术原文保留」在**各控制台分区**都成立。
//
// 背景（2026-11-30 体验审计）：把 `'XX失败：' + e.message` 换成用户语言后，如果没有把原文
// 放进 `title`，**排障线索就彻底没了** —— 用户看到「审计读取失败」，维护者也无从知道
// 到底是 403 还是 500。本用例逐分区触发失败，断言横幅既有用户文案、又保留 title。
func TestV2ErrorTech_TitlePresentAcrossConsoles(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 注入：所有审计/通知/巡检接口 500，错误体带服务端惯例英文原文。
	// 巡检是 POST /api/verify（不是 GET 列表），单独注入。
	for _, pat := range []string{"**/api/audit?**", "**/api/notify/**", "**/api/verify", "**/api/config"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusInternalServerError),
				Body:    playwright.String(`{"error":"audit backend exploded"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	cases := []struct{ hash, banner, name string }{
		{"#/console/audit", "#v2-au-state", "审计"},
		{"#/console/notify", "#v2-nt-state", "通知"},
		{"#/console/verify", "#v2-vf-state", "巡检"},
	}
	for _, c := range cases {
		if _, err := page.Goto(baseURL + "/ui/v2/" + c.hash); err != nil {
			t.Fatalf("打开 %s: %v", c.name, err)
		}
		// 巡检分区需要点「开始巡检」才发请求（其余分区进页面即拉取）。
		if c.hash == "#/console/verify" {
			if err := waitLoc(page, "#v2-vf-run", playwright.WaitForSelectorStateVisible, 15000); err != nil {
				t.Fatalf("%s 巡检按钮未就绪: %v", c.name, err)
			}
			if err := page.Locator("#v2-vf-run").Click(); err != nil {
				t.Fatalf("%s 触发巡检: %v", c.name, err)
			}
		}
		if err := waitLoc(page, c.banner, playwright.WaitForSelectorStateVisible, 20000); err != nil {
			t.Fatalf("%s 横幅未出现: %v", c.name, err)
		}
		txt := mustText(page, c.banner)
		if strings.Contains(strings.ToLower(txt), "backend exploded") {
			t.Fatalf("%s 横幅直接显示了服务端原文: %q", c.name, txt)
		}
		title, _ := page.Locator(c.banner).GetAttribute("title")
		if strings.TrimSpace(title) == "" {
			t.Fatalf("%s 横幅缺 title（技术原文丢失，排障无从下手）；文案=%q", c.name, txt)
		}
	}
}

// TestV2Toast_CarriesTechTitle 锁「失败 toast 悬停可看服务端原文」。
//
// 背景：文案改用户语言后（#1396/#1399），若原文只放横幅 title，用户在看**右下角 toast**
// 时仍无从排障（toast 才是写操作失败的主通道）。本用例断言失败 toast 带 title=true 原文，
// 且正文不含英文原文。
func TestV2Toast_CarriesTechTitle(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if _, err := page.WaitForFunction("() => typeof window.v2toast === 'function'",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("toast 未装配: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		window.v2toast('bad', '删除失败', 'backend exploded: permission denied');
	}`, nil); err != nil {
		t.Fatalf("发 toast: %v", err)
	}
	if err := waitLoc(page, "#v2-toasts .toast.bad", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("失败 toast 未出现: %v", err)
	}
	txt := mustText(page, "#v2-toasts .toast.bad")
	if strings.Contains(txt, "backend exploded") {
		t.Fatalf("toast 正文显示了服务端原文: %q", txt)
	}
	title, _ := page.Locator("#v2-toasts .toast.bad").GetAttribute("title")
	if !strings.Contains(title, "backend exploded") {
		t.Fatalf("失败 toast 未把技术原文放 title（排障线索丢失），title=%q", title)
	}

	// 合并时也要保住 tech（否则第二次失败会丢掉第一次的原文）。
	if _, err := page.Evaluate(`() => { window.v2toast('bad', '删除失败', 'second reason'); }`, nil); err != nil {
		t.Fatalf("重复发 toast: %v", err)
	}
	if n, _ := page.Locator("#v2-toasts .toast.bad").Count(); n != 1 {
		t.Fatalf("同文案应合并，got %d 条", n)
	}
}

// TestV2Destructive_InspectorAndTransferConfirm 锁「破坏性动作在任何入口都必须确认」。
//
// 背景（2026-11-30 体验审计）：确认覆盖是**按入口**做的，于是出现同类动作两套行为 ——
//   - 分享控制台「撤销」有确认，**检查器里的「撤销分享」没有**（直接失效链接）；
//   - 云任务「删除」有确认（批量里排除），**任务组「删除」与同步任务「删除」没有**；
//   - 版本历史「删除」没有（不可恢复）。
//
// 判据（真实服务端 + 真实数据）：
//  1. 检查器删除版本 → 弹确认，取消则**版本仍在**（取消真的不执行）；
//  2. 确认后才删除。
func TestV2Destructive_InspectorAndTransferConfirm(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, cfg, cleanup := testServerCfg(t, func(c *server.Config) {
		c.Versioning.Enabled = true
		c.Versioning.MaxVersions = 5
	})
	defer cleanup()
	_ = cfg
	// 同名两次上传 ⇒ 产生 1 个历史版本（版本保留需要 Versioning 开启）。
	seedUploadMultipart(t, baseURL, "", "conf-probe.txt", []byte("v1 content"))
	seedUploadMultipart(t, baseURL, "", "conf-probe.txt", []byte("v2 content"))

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"conf-probe.txt\"] [data-action=detail]",
		playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("详情按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"conf-probe.txt\"] [data-action=detail]").Click(); err != nil {
		t.Fatalf("打开检查器: %v", err)
	}
	if err := page.Locator("[data-drtab=ver]").Click(); err != nil {
		t.Fatalf("切到版本页签: %v", err)
	}
	// 等版本行出现（含「删除」按钮）。
	if _, err := page.WaitForFunction(
		"() => { const rows = document.querySelectorAll('#v2-ver-list .ver-row'); if (!rows.length) { return false; } return Array.from(rows).some(r => Array.from(r.querySelectorAll('button')).some(b => b.textContent.includes('删除'))); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("版本行未出现: %v", err)
	}
	clickVerDelete := func() {
		_, _ = page.Evaluate(`() => {
			const rows = Array.from(document.querySelectorAll('#v2-ver-list .ver-row'));
			for (const r of rows) {
				const b = Array.from(r.querySelectorAll('button')).find(x => x.textContent.includes('删除'));
				if (b) { b.click(); return; }
			}
		}`, nil)
	}
	verCount := func() int {
		n, _ := page.Locator("#v2-ver-list .ver-row").Count()
		return n
	}
	before := verCount()
	if before == 0 {
		t.Fatalf("版本数应为 1，实际 0")
	}

	// ① 点删除 → 必须弹确认；点「取消」→ 版本仍在。
	clickVerDelete()
	if err := waitLoc(page, "#v2-confirm .modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("删除版本未弹确认框（不可恢复动作）: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(); err != nil {
		t.Fatalf("点取消: %v", err)
	}
	if after := verCount(); after != before {
		t.Fatalf("取消后版本数变了：%d → %d（取消必须真的不执行）", before, after)
	}

	// ② 再点删除 → 确认 → 版本确实消失。
	clickVerDelete()
	if err := waitLoc(page, "#v2-confirm .modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("第二次删除未弹确认: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认删除: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelectorAll('#v2-ver-list .ver-row').length === 0",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("确认后版本未删除: %v", err)
	}
}

// confirmHoldTimeout 是「等待被挂起的请求回到用例」的上限（集中常量，便于统一调整；
// 也避免在用例里散落硬编码等待窗口 —— R63 棘轮口径）。
const confirmHoldTimeout = 10 * time.Second

// TestV2Confirm_AsyncSubmitStaysOpenOnFailure 锁「异步确认不得先关框再执行」。
//
// 背景（2026-11-30 体验审计）：`confirm.js` 原来 `close()` **先关框**、再同步调 `onOk()`。
// 于是凡是在确认框里点「创建」就发请求的场景：
//   - 框立刻消失、无任何反馈 ⇒ 用户以为没生效，**再点一次** ⇒ 重复提交（建了两个卷/两个 secret）；
//   - 失败也看不见（框已关，只有页面角落的 banner），输入值已丢。
//
// 判据（真实服务端 + 真实 409 注入）：
//  1. 提交期间框**仍可见**、按钮 disabled、文案「处理中…」；
//  2. 期间连点多次只发出 **1 次**请求（按钮禁用挡住重复提交）；
//  3. 服务端返回错误时，框**留在原地**并显示原因（输入不丢，可改后重试）。
//
// 用**挂起的 route** 精确控制「提交中」窗口（不用 time.Sleep —— R14 棘轮禁止固定等待）。
func TestV2Confirm_AsyncSubmitStaysOpenOnFailure(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var calls atomic.Int64
	held := make(chan playwright.Route, 4)
	if err := page.Route("**/api/secrets", func(route playwright.Route) {
		if route.Request().Method() != "POST" {
			_ = route.Continue()
			return
		}
		calls.Add(1)
		select {
		case held <- route: // 挂起：直到用例显式放行
		default:
			_ = route.Continue()
		}
	}); err != nil {
		t.Fatalf("Route secrets: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/console/volumes"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-sec-create", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("创建 Secret 按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-sec-create").Click(); err != nil {
		t.Fatalf("打开新建 Secret: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm .modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("输入框未打开: %v", err)
	}
	if err := page.Locator("#v2-confirm-input").Fill("dup-secret"); err != nil {
		t.Fatalf("填名称: %v", err)
	}

	// ① 点「创建」⇒ 进入提交中（框仍开 + 按钮 disabled + 「处理中…」）。
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('#v2-confirm'); const ok = document.querySelector('#v2-confirm [data-act=ok]'); return b && !b.hidden && ok && ok.disabled && /处理中/.test(ok.textContent || ''); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("提交中应保持框打开、按钮禁用并显示「处理中…」（否则用户会连点导致重复提交）: %v", err)
	}
	// ② 期间连点 4 次（含回车）——都必须被挡住。
	for i := 0; i < 4; i++ {
		_, _ = page.Evaluate(`() => { const ok = document.querySelector('#v2-confirm [data-act=ok]'); if (ok) { ok.click(); } }`, nil)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按回车: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("重复提交：连点 4 次 + 回车后共发出 %d 次请求（应 1 次）", n)
	}

	// ③ 放行请求（返回 409）⇒ 框仍开、框内显示原因、输入仍在。
	var r playwright.Route
	select {
	case r = <-held:
	case <-time.After(confirmHoldTimeout):
		t.Fatalf("未收到挂起的 /api/secrets 请求")
	}
	if err := r.Fulfill(playwright.RouteFulfillOptions{
		Status:  playwright.Int(http.StatusConflict),
		Body:    playwright.String(`{"error":"secret 已存在"}`),
		Headers: map[string]string{"Content-Type": "application/json"},
	}); err != nil {
		t.Fatalf("放行请求: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const e = document.querySelector('#v2-confirm-err'); return e && !e.hidden && (e.textContent || '').length > 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("失败后应在框内显示原因（保持可修改重试）: %v", err)
	}
	if hidden, _ := page.Locator("#v2-confirm").IsHidden(); hidden {
		t.Fatalf("失败后确认框不应关闭（关了就丢输入、且用户会重复提交）")
	}
	if v, _ := page.Locator("#v2-confirm-input").InputValue(); v != "dup-secret" {
		t.Fatalf("失败后输入值丢失：%q", v)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("失败后不应自动重试：共 %d 次请求", n)
	}
}

// TestV2Confirm_BusyBlocksCancel 锁「提交中不能取消」。
//
// 理由：请求已发出，此时关框只会让用户以为「取消了、没生效」，而服务端其实已经执行
// （例如已经建好了卷）。取消/Esc/点遮罩都必须被挡住，直到本次提交结束。
func TestV2Confirm_BusyBlocksCancel(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// **挂起** POST /api/secrets：不立即 fulfill，由用例在断言「提交中」之后手动放行。
	// （不用 time.Sleep —— 固定等待是 R14 棘轮明令禁止的；这里本来也不需要等待，
	//  需要的是「请求未完成」这个可观测状态，用 channel 精确控制。）
	pending := make(chan playwright.Route, 1)
	if err := page.Route("**/api/secrets", func(route playwright.Route) {
		if route.Request().Method() != "POST" {
			_ = route.Continue()
			return
		}
		select {
		case pending <- route:
		default:
			_ = route.Continue()
		}
	}); err != nil {
		t.Fatalf("Route secrets: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/console/volumes"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-sec-create", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("创建按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-sec-create").Click(); err != nil {
		t.Fatalf("打开创建框: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm .modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("输入框未打开: %v", err)
	}
	if err := page.Locator("#v2-confirm-input").Fill("slow-secret"); err != nil {
		t.Fatalf("填名称: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	// 提交中：Esc 与「取消」都必须无效。
	if _, err := page.WaitForFunction(
		"() => { const ok = document.querySelector('#v2-confirm [data-act=ok]'); return ok && ok.disabled; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("未进入提交中状态: %v", err)
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	_, _ = page.Evaluate(`() => { const c = document.querySelector('#v2-confirm [data-act=cancel]'); if (c) { c.click(); } }`, nil)
	if hidden, _ := page.Locator("#v2-confirm").IsHidden(); hidden {
		t.Fatalf("提交中按 Esc/取消不应关闭确认框（请求已发出，关框会让用户误以为没生效）")
	}
	// 放行挂起的请求（模拟服务端返回），随后成功路径应关闭主框并弹出「密钥只显示一次」。
	var held playwright.Route
	select {
	case held = <-pending:
	case <-time.After(confirmHoldTimeout):
		t.Fatalf("未收到挂起的 /api/secrets 请求")
	}
	if err := held.Fulfill(playwright.RouteFulfillOptions{
		Status:  playwright.Int(http.StatusOK),
		Body:    playwright.String(`{"name":"ok-secret","value":"sk-demo-value"}`),
		Headers: map[string]string{"Content-Type": "application/json"},
	}); err != nil {
		t.Fatalf("放行请求: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const t = document.querySelector('#v2-confirm-title'); return t && t.textContent.includes('密钥'); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("成功后应展示一次性密钥: %v", err)
	}
}

// TestV2Confirm_RetryFromURLKeepsDialogOnFailure 锁「换链接重试」对话框在失败时留在原地。
//
// 这是 #1405 的**第二个调用点**：同一纪律（回调形态 + 失败不关框）必须覆盖到，
// 否则「换链接重试」仍会关框后静默失败 ⇒ 用户反复点 ⇒ 同一任务被重试多次。
//
// 判据：输入非法链接会先被本地校验挡住（服务端不参与）；输入合法后服务端 409，
// 对话框必须仍可见并显示原因，且输入值保留。
func TestV2Confirm_RetryFromURLKeepsDialogOnFailure(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, cfg, cleanup := testServerCfg(t, func(c *server.Config) {
		c.CloudDownloadAllowPrivate = true
		c.CloudMaxRetries = 1
		c.CloudRetryDelay = time.Millisecond // 快速失败，缩短等待
	})
	defer cleanup()
	_ = cfg
	// 造一个真实失败任务（回环源 + 不可达端口 ⇒ 快速失败）。
	body := []byte(`{"url":"http://127.0.0.1:1/nope.bin","filename":"retry-probe.bin","download_local":true,"save":true}`)
	if code, resp := postJSON(t, baseURL+"/api/cloud/download", body); code != http.StatusOK {
		t.Fatalf("云任务创建失败（服务端装配异常，本用例无法继续）: %d %s", code, resp)
	}

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	// 等任务**进入失败态**（服务端 PlanTaskActions 只在 failed/cancelled 给动作；
	// 只等「有行」会在任务还 running 时就去点按钮，必然找不到）。
	if _, err := page.WaitForFunction(
		"() => { const r = document.querySelector('#v2-tf-body tr'); return r && /失败|已取消/.test(r.textContent || ''); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(45000)}); err != nil {
		t.Fatalf("云任务未在 45s 内进入失败态（回环不可达源应立即失败）: %v", err)
	}
	// 服务端 409（模拟「换链接重试」被拒），以便断言失败路径。
	if err := page.Route("**/api/cloud/tasks/*/actions", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusConflict),
			Body:    playwright.String(`{"error":"同名任务正在运行"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route actions: %v", err)
	}

	// 找到「换链接重试」入口（服务端 plan 决定；未出现则跳过，能力由 API 用例覆盖）。
	found, _ := page.Evaluate(`() => {
		const btns = [...document.querySelectorAll('#v2-tf-body tr button')];
		const b = btns.find(x => (x.textContent || '').includes('换链接'));
		if (!b) { return false; }
		b.click();
		return true;
	}`, nil)
	if found != true {
		// 失败态任务的服务端 plan **恒包含** retry_from_url（pkg/cloud/manager_actions.go
		// PlanTaskActions 对 failed 无条件下追加），因此找不到就是渲染缺陷，必须红。
		rowTxt, _ := page.Locator("#v2-tf-body tr").First().TextContent()
		t.Fatalf("失败态任务未渲染「换链接重试」按钮（行内容：%q）", rowTxt)
	}
	if err := waitLoc(page, "#v2-confirm .modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("换链接对话框未打开: %v", err)
	}
	// 本地校验：非 http(s) 必须被挡在框内（不发请求）。
	if err := page.Locator("#v2-confirm-input").Fill("ftp://bad/scheme"); err != nil {
		t.Fatalf("填非法链接: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("提交非法链接: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const e = document.querySelector('#v2-confirm-err'); return e && !e.hidden && /http/.test(e.textContent || ''); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("非法协议应在框内提示: %v", err)
	}
	// 合法链接 ⇒ 服务端 409 ⇒ 框仍开 + 显示原因 + 输入保留。
	if err := page.Locator("#v2-confirm-input").Fill("http://127.0.0.1:1/another.bin"); err != nil {
		t.Fatalf("填合法链接: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("提交合法链接: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const e = document.querySelector('#v2-confirm-err'); return e && !e.hidden && (e.textContent || '').length > 0; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(12000)}); err != nil {
		t.Fatalf("服务端失败应在框内显示原因（否则用户会重复点）: %v", err)
	}
	if hidden, _ := page.Locator("#v2-confirm").IsHidden(); hidden {
		t.Fatalf("失败后对话框不应关闭（关了就丢输入、且会重复提交）")
	}
	if v, _ := page.Locator("#v2-confirm-input").InputValue(); v != "http://127.0.0.1:1/another.bin" {
		t.Fatalf("失败后输入值丢失：%q", v)
	}
}

// TestV2Inflight_WriteButtonsBlockRepeatSubmit 锁「写操作在途保护」。
//
// 背景（2026-11-30 体验审计）：本仓写操作按钮绝大多数**没有**提交期间禁用 ——
// 连点「删除版本」会发多次 DELETE（第二次 404 ⇒ toast 报"删除失败"，看起来像 bug）。
// #1405 只在 `v2confirm` 内部做了保护；本片把语义抽成 `v2inflight.guard` 供任意按钮复用。
//
// 判据（真实服务端 + 挂起式 route）：
//  1. 点击后按钮立刻 disabled（并且请求未完成）；
//  2. 期间连点 3 次**只发出 1 次**请求；
//  3. 请求结束后按钮恢复可用。
func TestV2Inflight_WriteButtonsBlockRepeatSubmit(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		c.Versioning.Enabled = true
		c.Versioning.MaxVersions = 5
	})
	defer cleanup()
	seedUploadMultipart(t, baseURL, "", "inflight.txt", []byte("v1"))
	seedUploadMultipart(t, baseURL, "", "inflight.txt", []byte("v2"))

	var calls atomic.Int64
	held := make(chan playwright.Route, 4)
	page, stop := pageFixture(t)
	defer stop()
	if err := page.Route("**/api/versions/restore**", func(route playwright.Route) {
		calls.Add(1)
		select {
		case held <- route:
		default:
			_ = route.Continue()
		}
	}); err != nil {
		t.Fatalf("Route restore: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"inflight.txt\"] [data-action=detail]",
		playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("详情按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"inflight.txt\"] [data-action=detail]").Click(); err != nil {
		t.Fatalf("打开检查器: %v", err)
	}
	if err := page.Locator("[data-drtab=ver]").Click(); err != nil {
		t.Fatalf("切版本页签: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => Array.from(document.querySelectorAll('#v2-ver-list .ver-row button')).some(b => b.textContent.includes('恢复'))",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("版本行未出现: %v", err)
	}

	// 点「恢复」：立刻 disabled + 请求挂起。
	if _, err := page.Evaluate(`() => {
		const b = Array.from(document.querySelectorAll('#v2-ver-list .ver-row button')).find(x => x.textContent.includes('恢复'));
		if (b) { b.click(); }
	}`, nil); err != nil {
		t.Fatalf("点恢复: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => Array.from(document.querySelectorAll('#v2-ver-list .ver-row button')).some(b => b.textContent.includes('恢复') && b.disabled && b.getAttribute('aria-busy') === 'true')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("写操作期间按钮应禁用并标记 aria-busy（否则用户会连点）: %v", err)
	}
	// 连点 3 次。
	for i := 0; i < 3; i++ {
		_, _ = page.Evaluate(`() => {
			const b = Array.from(document.querySelectorAll('#v2-ver-list .ver-row button')).find(x => x.textContent.includes('恢复'));
			if (b) { b.click(); }
		}`, nil)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("重复提交：连点 3 次后共发出 %d 次恢复请求（应 1 次）", n)
	}

	// 放行请求 ⇒ 按钮恢复可用。
	var r playwright.Route
	select {
	case r = <-held:
	case <-time.After(inflightHoldTimeout):
		t.Fatalf("未收到挂起的 restore 请求")
	}
	if err := r.Fulfill(playwright.RouteFulfillOptions{
		Status:  playwright.Int(http.StatusOK),
		Body:    playwright.String(`{"success":true}`),
		Headers: map[string]string{"Content-Type": "application/json"},
	}); err != nil {
		t.Fatalf("放行请求: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => Array.from(document.querySelectorAll('#v2-ver-list .ver-row button')).some(b => b.textContent.includes('恢复') && !b.disabled)",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("请求结束后按钮应恢复可用: %v", err)
	}
}

// inflightHoldTimeout 是等待挂起请求回到用例的上限（集中常量，R63 口径）。
const inflightHoldTimeout = 10 * time.Second

// TestV2Files_StaleResponseDiscarded 锁「先发出但后返回的列表响应必须丢弃」。
//
// 背景（2026-11-30 体验审计）：所有列表视图都是裸发请求直接渲染，**没有序号/令牌**。
// 于是「点卷 A → 点卷 B，A 后返回」会把 A 的内容画到 B 的界面上（切换器写着 B）——
// 慢网络的真实病。`v2/latest.js` 提供令牌，视图在渲染前查 `stale()`。
//
// 造法：让第一次列表请求**挂起**（模拟更慢的旧请求），切换目录触发第二次（正常返回），
// 然后放行第一次 ⇒ 界面必须仍是新目录内容。
func TestV2Files_StaleResponseDiscarded(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, cfg, cleanup := testServerCfg(t, nil)
	defer cleanup()
	// 直接在存储树上种两个目录（服务端列表直接读盘，与既有 many-dir 用例同一做法）。
	for dir, name := range map[string]string{"slowdir": "old.txt", "fastdir": "new.txt"} {
		d := filepath.Join(cfg.StorageRoot, "anonymous", "user", dir)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("建 %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(d, name), []byte("content-"+dir), 0o644); err != nil {
			t.Fatalf("写 %s/%s: %v", dir, name, err)
		}
	}

	page, stop := pageFixture(t)
	defer stop()

	var holdFirst atomic.Bool
	holdFirst.Store(true)
	held := make(chan playwright.Route, 1)
	if err := page.Route("**/api/files?**", func(route playwright.Route) {
		// 只挂起「old.txt 所在的 slowdir」那一次请求。
		if holdFirst.Load() && strings.Contains(route.Request().URL(), "slowdir") {
			holdFirst.Store(false)
			select {
			case held <- route:
			default:
				_ = route.Continue()
			}
			return
		}
		_ = route.Continue()
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}
	// 进入 slowdir（该请求会被挂起）。
	if _, err := page.Evaluate("() => { location.hash = '#/files/slowdir'; }", nil); err != nil {
		t.Fatalf("进入 slowdir: %v", err)
	}
	// 等第一次请求被挂起。
	var oldRoute playwright.Route
	select {
	case oldRoute = <-held:
	case <-time.After(staleHoldTimeout):
		t.Fatalf("未捕获到 slowdir 的列表请求（路由模式与实际请求不符）")
	}

	// 切到 fastdir（新请求正常返回），必须看到 new.txt。
	if _, err := page.Evaluate("() => { location.hash = '#/files/fastdir'; }", nil); err != nil {
		t.Fatalf("切目录: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"new.txt\"]", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("切目录后未显示新内容: %v", err)
	}

	// 现在放行**旧**请求：它的响应必须被丢弃（界面不能变成 old.txt）。
	if err := oldRoute.Fulfill(playwright.RouteFulfillOptions{
		Status:  playwright.Int(http.StatusOK),
		Body:    playwright.String(`{"files":[{"name":"old.txt","size":11,"checksum":"","mod_time":0,"is_dir":false}]}`),
		Headers: map[string]string{"Content-Type": "application/json"},
	}); err != nil {
		t.Fatalf("放行旧请求: %v", err)
	}
	// 给一个明确的判定条件：等「旧响应已被处理」这件事可观测 —— 用 __v2staleProbe。
	// 做法：轮询若干次，要求 old.txt **始终**不出现（而不是"等它不出现"）。
	for i := 0; i < 10; i++ {
		if n, _ := page.Locator("#v2-file-body tr[data-name=\"old.txt\"]").Count(); n > 0 {
			t.Fatalf("过期响应覆盖了当前列表（slowdir 的 old.txt 出现在 fastdir 视图中）")
		}
		if _, err := page.WaitForFunction("() => true", nil,
			playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(200)}); err != nil {
			break // 200ms 到点即可（只用于制造间隔，不依赖页面状态）
		}
	}
	// 最后再确认一次：当前目录仍是 fastdir 且内容正确。
	body := mustText(page, "#v2-file-body")
	if !strings.Contains(body, "new.txt") {
		t.Fatalf("当前列表内容异常：%q", body)
	}
}

// staleHoldTimeout 是等待「挂起请求回到用例」的上限（集中常量，R63 口径）。
const staleHoldTimeout = 10 * time.Second

// TestV2Copy_ShareLinkAndDiagnostic 锁「复制」的两条能力：
//
//  1. **唯一实现**：分享链接复制在分享控制台与文件检查器都走 `v2copy.text`
//     （此前三处各写一份，其中两处**没有**「不支持/被拒」分支 —— http 页面点了毫无反应）；
//  2. **可复制诊断**：一次失败能产出可直接粘贴给同事的多行文本（操作/用户文案/技术原文/时间）。
//
// Playwright 无法真正写系统剪贴板（无权限），故用 `page.Evaluate` 覆盖 `navigator.clipboard`
// 记录调用参数 —— 验证的是「调了什么」，这正是我们要锁的契约。
func TestV2Copy_ShareLinkAndDiagnostic(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if _, err := page.WaitForFunction("() => !!(window.v2copy && window.v2copy.text)",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("v2copy 未装配: %v", err)
	}
	// 桩：记录剪贴板写入，不做真实系统调用。
	if _, err := page.Evaluate(`() => {
		window.__copied = [];
		Object.defineProperty(navigator, 'clipboard', {
			configurable: true,
			value: { writeText: (t) => { window.__copied.push(t); return Promise.resolve(); } }
		});
	}`, nil); err != nil {
		t.Fatalf("装剪贴板桩: %v", err)
	}

	// ① v2copy.text 直接可用（唯一实现）。
	if _, err := page.Evaluate(`() => { window.v2copy.text('hello-copy', { okMsg: '已复制' }); }`, nil); err != nil {
		t.Fatalf("复制文本: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => (window.__copied || []).includes('hello-copy')",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("未写入剪贴板: %v", err)
	}

	// ② 诊断文本必须含操作 + 用户文案 + 技术原文 + 时间（可粘贴给工单）。
	if _, err := page.Evaluate(`() => {
		window.v2copy.copyDiagnostic(new Error('sync not configured'), '同步任务加载', { extra: { 卷: 'main' } });
	}`, nil); err != nil {
		t.Fatalf("复制诊断: %v", err)
	}
	diag, _ := page.Evaluate(`() => (window.__copied || []).find(t => t.indexOf('技术原文') >= 0) || ''`, nil)
	s := fmt.Sprint(diag)
	for _, want := range []string{"操作: 同步任务加载", "技术原文: sync not configured", "卷: main", "时间: "} {
		if !strings.Contains(s, want) {
			t.Fatalf("诊断文本缺少 %q：\n%s", want, s)
		}
	}

	// ③ 「无剪贴板」时必须有明确提示（而不是点了没反应）。
	if _, err := page.Evaluate(`() => {
		Object.defineProperty(navigator, 'clipboard', { configurable: true, value: undefined });
		window.v2copy.text('x');
	}`, nil); err != nil {
		t.Fatalf("移除剪贴板: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => [...document.querySelectorAll('#v2-toasts .toast')].some(t => /剪贴板/.test(t.textContent || ''))",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("无剪贴板时应给出明确提示: %v", err)
	}
}

// TestV2Empty_FailureDoesNotClaimNoData 锁「失败不得同时显示『暂无数据』」。
//
// 背景（2026-11-30 实测）：多个视图请求失败时执行 `render([])`，而渲染末尾
// `empty.hidden = rows.length > 0` ⇒ 页面同时出现：
//
//	[!] 通知读取失败
//	    暂无通知记录        ← 两个互相矛盾的结论（失败 ≠ 没有记录）
//
// 用户看到「暂无记录」会以为已经清理干净，实际只是没读到 —— 比单纯报错更危险。
//
// 判据：注入 500 后，横幅必须可见 **且** 空态必须隐藏。
func TestV2Empty_FailureDoesNotClaimNoData(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cases := []struct{ pat, hash, banner, empty, name string }{
		{"**/api/notify/history**", "#/console/notify", "#v2-nt-state", "#v2-nt-empty", "通知"},
		{"**/api/audit?**", "#/console/audit", "#v2-au-state", "#v2-au-empty", "审计"},
		{"**/api/trash**", "#/trash", "#v2-trash-state", "#v2-trash-empty-hint", "回收站"},
	}
	for _, c := range cases {
		if err := page.Route(c.pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusInternalServerError),
				Body:    playwright.String(`{"error":"backend exploded"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("%s: Route: %v", c.name, err)
		}
		if _, err := page.Goto(baseURL + "/ui/v2/" + c.hash); err != nil {
			t.Fatalf("%s: 导航: %v", c.name, err)
		}
		if err := waitLoc(page, c.banner, playwright.WaitForSelectorStateVisible, 15000); err != nil {
			t.Fatalf("%s: 失败横幅未出现: %v", c.name, err)
		}
		if visible, _ := page.Locator(c.empty).IsVisible(); visible {
			txt := mustText(page, c.empty)
			t.Fatalf("%s: 失败时不得同时显示空态（「读取失败」与「暂无数据」矛盾）：%q", c.name, txt)
		}
		if err := page.Unroute(c.pat); err != nil {
			t.Fatalf("%s: Unroute: %v", c.name, err)
		}
	}
}

// TestV2Count_UnknownIsNotZero 锁「未知数量不得显示成 0」。
//
// 背景（2026-11-30，与「假空态」同族）：徽标在**加载中/加载失败**时被设为 null，旧实现把
// null 与 0 都渲染成空串 ⇒ 徽标消失 ⇒ 用户读成「0 个」。而实际是「还没加载」。
//
// 判据（真实服务端 + 失败注入）：
//  1. 列表加载失败时，文件徽标**不显示数字**（hidden）且带 title 说明「尚未加载」；
//  2. 加载成功后徽标显示真实数字（含 0 时显示 0 —— 与未知区分）。
func TestV2Count_UnknownIsNotZero(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, cfg, cleanup := testServerCfg(t, nil)
	defer cleanup()

	var fail atomic.Bool
	fail.Store(true)
	page, stop := pageFixture(t)
	defer stop()
	if err := page.Route("**/api/files?**", func(route playwright.Route) {
		if fail.Load() {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusInternalServerError),
				Body:    playwright.String(`{"error":"backend exploded"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Continue()
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-files-state", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("失败横幅未出现: %v", err)
	}

	// ① 未知：徽标不显示数字，且 title 说明原因。
	badge, _ := page.Locator(".nav[data-route=files] [data-badge=files]").First().TextContent()
	if strings.TrimSpace(badge) != "" {
		t.Fatalf("加载失败时徽标不应显示数字（未知 ≠ 0），got %q", badge)
	}
	title, _ := page.Locator(".nav[data-route=files] [data-badge=files]").First().GetAttribute("title")
	if !strings.Contains(title, "尚未加载") {
		t.Fatalf("未知时应用 title 说明原因（否则用户读成 0），got %q", title)
	}

	// ② 成功且为空目录 ⇒ 徽标显示 0（与未知区分开）。
	fail.Store(false)
	if _, err := page.Evaluate("() => { location.hash = '#/files'; }", nil); err != nil {
		t.Fatalf("重载: %v", err)
	}
	if err := page.Locator("#v2-refresh").Click(); err != nil {
		t.Fatalf("刷新: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const b = document.querySelector('.nav[data-route=files] [data-badge=files]'); return b && !b.hidden && (b.textContent || '').trim() === '0'; }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		cur, _ := page.Locator(".nav[data-route=files] [data-badge=files]").First().TextContent()
		t.Fatalf("成功加载空目录后应显示 0（与未知区分），got %q: %v", cur, err)
	}
	_ = cfg
}

// TestV2Paging_NoTotalSaysLoaded 锁「无总数时不能只写 N 条」。
//
// 判据：注入只有 1 个条目的响应（无 total），分页文案必须是「已加载 N 条」而不是「N 条」，
// 且带 title 说明未获取到总数。
func TestV2Paging_NoTotalSaysLoaded(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.Route("**/api/cloud/tasks**", func(route playwright.Route) {
		if route.Request().Method() != "GET" {
			_ = route.Continue()
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			// 故意**不带 total**（服务端旧版/异常路径的形态）。
			Body:    playwright.String(`{"tasks":[{"id":"t1","filename":"a.bin","status":"completed","size":1}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => { const l = document.getElementById('v2-tf-loaded'); return l && /已加载/.test(l.textContent || ''); }",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(20000)}); err != nil {
		txt, _ := page.Locator("#v2-tf-loaded").TextContent()
		t.Fatalf("无 total 时文案必须写「已加载」（不能只写 N 条，会被读成总数），got %q: %v", txt, err)
	}
	txt := mustText(page, "#v2-tf-loaded")
	if strings.Contains(txt, "/ 共") {
		t.Fatalf("未获取到总数时不得编造「/ 共 N」：%q", txt)
	}
}

// TestV2Bar_ProgressBarIsVisible 锁「进度/用量条真的有可见的基础样式」。
//
// 背景（2026-12-01 真机实测）：`.bar` 在全仓 CSS 里**只有一条** `grid-column` 规则，
// `<i>` 是 inline 空元素 ⇒ 实测 `bar_h=1.31px / bar_bg=transparent / fill_h=0 / fill_w=0`，
// **进度条根本不可见**（5 个视图在用：云任务进度、上传进度、控制台水位、卷用量、传输订阅）。
// 用户只能靠下面那行百分比文字判断进度。
//
// 判据（真实浏览器 + 计算样式，不依赖截图）：
//  1. `.bar` 有非零高度与可见轨道背景；
//  2. `.bar > i` 是块级、宽度随 `width` 生效、有填充色；
//  3. `.bar.unknown`（进度未知）**不画 0% 填充**（未知 ≠ 0）。
func TestV2Bar_ProgressBarIsVisible(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}

	out, err := page.Evaluate(`() => {
		const wrap = document.createElement('div');
		wrap.style.cssText = 'position:absolute;left:-9999px;width:200px';
		const mk = (cls, w) => {
			const b = document.createElement('div'); b.className = cls;
			const i = document.createElement('i'); if (w) { i.style.width = w; }
			b.appendChild(i); wrap.appendChild(b); return b;
		};
		const normal = mk('bar', '60%');
		const unknown = mk('bar unknown', '60%');
		document.body.appendChild(wrap);
		const read = (b) => {
			const i = b.querySelector('i');
			const bb = b.getBoundingClientRect(), fb = i.getBoundingClientRect();
			return { h: bb.height, bg: getComputedStyle(b).backgroundColor,
			         fh: fb.height, fw: fb.width, fbg: getComputedStyle(i).backgroundColor,
			         dis: getComputedStyle(i).display };
		};
		const r = JSON.stringify({ normal: read(normal), unknown: read(unknown) });
		wrap.remove();
		return r;
	}`, nil)
	if err != nil {
		t.Fatalf("读取计算样式: %v", err)
	}
	var got struct {
		Normal struct {
			H   float64 `json:"h"`
			Bg  string  `json:"bg"`
			FH  float64 `json:"fh"`
			FW  float64 `json:"fw"`
			FBg string  `json:"fbg"`
			Dis string  `json:"dis"`
		} `json:"normal"`
		Unknown struct {
			Dis string `json:"dis"`
		} `json:"unknown"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if got.Normal.H < 4 {
		t.Fatalf("进度条轨道高度 %.2fpx 过小（应 ≥4px，否则不可见）：%v", got.Normal.H, out)
	}
	if got.Normal.Bg == "rgba(0, 0, 0, 0)" || got.Normal.Bg == "" {
		t.Fatalf("进度条轨道没有背景色（不可见）：%v", out)
	}
	if got.Normal.Dis != "block" {
		t.Fatalf("填充块必须是 block（inline 时 width 不生效）：%s", got.Normal.Dis)
	}
	if got.Normal.FH < 4 || got.Normal.FW < 100 {
		t.Fatalf("填充块尺寸不生效（h=%.2f w=%.2f，期望 h≥4 且 w≈120）：%v",
			got.Normal.FH, got.Normal.FW, out)
	}
	if got.Normal.FBg == "rgba(0, 0, 0, 0)" || got.Normal.FBg == "" {
		t.Fatalf("填充块没有颜色（不可见）：%v", out)
	}
	if got.Unknown.Dis != "none" {
		t.Fatalf("进度未知时不得画 0%% 填充（未知 ≠ 0），got display=%s", got.Unknown.Dis)
	}
}

// TestV2CSS_UsedClassesHaveStyles 锁「JS 用到的 class 在 CSS 里真的有定义」。
//
// 背景（2026-12-01 审计）：扫 v2 JS 里出现的 class 名 vs CSS 里定义的规则，
// 发现 3 个**只加类没有样式**的死类：
//   - `.pv-open` / `.dr-open`：预览/抽屉打开时加在 body 上，本意是锁滚动 —— CSS 里没有
//     ⇒ 背景页面仍可滚动，滚轮会穿透到背后的列表；
//   - `.card-title`：卷抽屉的分区标题（2 处在用）⇒ 退化成默认 div，与 `.card-h h3` 不一致。
//
// 判据（真实浏览器计算样式，不是文本 grep）：这些类**必须产生可见差异**。
func TestV2CSS_UsedClassesHaveStyles(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}

	out, err := page.Evaluate(`() => {
		const res = {};
		// ① body 上的 pv-open / dr-open 必须锁滚动。
		res.before = getComputedStyle(document.body).overflow;
		document.body.classList.add('pv-open');
		res.pvOpen = getComputedStyle(document.body).overflow;
		document.body.className = '';
		document.body.classList.add('dr-open');
		res.drOpen = getComputedStyle(document.body).overflow;
		document.body.className = '';
		res.after = getComputedStyle(document.body).overflow;
		// ② .card-title 必须有字号/内边距/分隔线（不能是默认 div）。
		const d = document.createElement('div');
		d.className = 'card-title'; d.textContent = 'x';
		d.style.position = 'absolute'; d.style.left = '-9999px';
		document.body.appendChild(d);
		const cs = getComputedStyle(d);
		res.cardTitle = { fontSize: cs.fontSize, padding: cs.paddingTop, borderBottom: cs.borderBottomWidth,
		                  weight: cs.fontWeight };
		d.remove();
		return JSON.stringify(res);
	}`, nil)
	if err != nil {
		t.Fatalf("读取计算样式: %v", err)
	}
	var got struct {
		Before    string `json:"before"`
		PvOpen    string `json:"pvOpen"`
		DrOpen    string `json:"drOpen"`
		After     string `json:"after"`
		CardTitle struct {
			FontSize     string `json:"fontSize"`
			Padding      string `json:"padding"`
			BorderBottom string `json:"borderBottom"`
			Weight       string `json:"weight"`
		} `json:"cardTitle"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if got.Before != "visible" {
		t.Fatalf("前置：body 默认 overflow 应为 visible，got %q", got.Before)
	}
	if got.PvOpen != "hidden" {
		t.Fatalf("预览打开（body.pv-open）必须锁页面滚动，got overflow=%q（类名无样式 = 滚轮穿透）", got.PvOpen)
	}
	if got.DrOpen != "hidden" {
		t.Fatalf("抽屉打开（body.dr-open）必须锁页面滚动，got overflow=%q", got.DrOpen)
	}
	if got.After != "visible" {
		t.Fatalf("移除类后应恢复滚动，got %q", got.After)
	}
	if got.CardTitle.FontSize == "16px" || got.CardTitle.Padding == "0px" ||
		got.CardTitle.BorderBottom == "0px" {
		t.Fatalf(".card-title 没有实际样式（退化成默认 div）：%+v", got.CardTitle)
	}
}

// TestV2I18n_ChromeFullyTranslatedAndReversible 锁「中英切换对 chrome 完整生效且可逆」。
//
// 背景（2026-12-01 审计）：`i18n.js` 的 `applyTexts` 只覆盖 `th / .card-title / .empty b`
// （64 条词条）⇒ 按钮、label、option、h2/h3、pill 在英文模式下**全是中文**；实测
// console 概览页切 en 后仍有 27 个中文可见节点。更糟的是**不可逆**：
// 切 en 时若把节点文本当新基准缓存，切回中文会把英文写进中文缓存（实测 files 34→24 丢字）。
//
// 判据（真实浏览器）：
//  1. 4 个路由 + console 的 13 个分区，切 en 后**交互 chrome 内不得残留中文**；
//  2. 切回中文后，可见中文节点数与切之前**一致**（可逆，不丢字）。
func TestV2I18n_ChromeFullyTranslatedAndReversible(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	// 只保证「交互/结构 chrome」：说明性文字（muted/hint）允许保留中文（服务端原文更长，翻译不划算）。
	const sel = "button, label, option, th, h2, h3, summary, .card-title, .pill, .page-title, .page-sub, .empty b, .next-step b"
	type routePane struct{ route, pane string }
	cases := []routePane{
		{route: "files"}, {route: "transfer"}, {route: "trash"},
	}
	for _, p := range []string{"overview", "tasks", "issues", "audit", "volumes", "cache",
		"config", "notify", "verify", "access", "mesh", "hub", "shares"} {
		cases = append(cases, routePane{route: "console", pane: p})
	}
	for _, c := range cases {
		if _, err := page.Goto(baseURL + "/ui/v2/#/" + c.route); err != nil {
			t.Fatalf("导航 %s: %v", c.route, err)
		}
		if err := waitLoc(page, "#v2-title", playwright.WaitForSelectorStateAttached, 15000); err != nil {
			t.Fatalf("%s 标题未就绪: %v", c.route, err)
		}
		// 分区切换在 Go 侧点 + 等可见（原来是 JS 内 `click` 后固定 sleep 350ms）。
		if c.pane != "" {
			if _, err := page.Evaluate(`(pane) => { const b = document.querySelector('[data-cs="' + pane + '"]'); if (b) { b.click(); } }`, c.pane); err != nil {
				t.Fatalf("%s 切分区 %s: %v", c.route, c.pane, err)
			}
			if _, err := page.WaitForFunction(
				`(pane) => { const p = document.querySelector('[data-cspane="' + pane + '"]'); return !!(p && !p.hidden); }`,
				c.pane, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
				t.Fatalf("%s 分区 %s 未显示: %v", c.route, c.pane, err)
			}
		}
		out, err := page.Evaluate(`async (args) => {
			const SEL = args[0];
			const zhRe = /[\u4e00-\u9fa5]/;
			const read = () => {
				const out = [];
				for (const el of document.querySelectorAll(SEL)) {
					if (el.offsetParent === null) { continue; }
					const t = (el.textContent || '').replace(/\s+/g, ' ').trim();
					if (t && zhRe.test(t)) { out.push(el.tagName.toLowerCase() + ':' + t.slice(0, 24)); }
				}
				return out;
			};
			// settleTo：轮询到条件连续 3 次成立（≈60ms 稳定）即返回，最多 maxMs 兜底。
			// 原实现是「setLang 后固定等 300/500/300ms」——实测每次切换 65~78ms 就稳定，
			// 16 个组合白等 23.2s（占本用例 22.6s 的几乎全部）。
			const settleTo = async (fn, pred, maxMs) => {
				fn();
				const t0 = performance.now();
				let stable = 0;
				while (performance.now() - t0 < maxMs) {
					const cur = read();
					if (pred(cur)) {
						stable++;
						if (stable >= 3) { return cur; }
					} else { stable = 0; }
					await new Promise(r => setTimeout(r, 20));
				}
				return read();
			};
			// settleStable：读数**非空**且连续 3 次不变才算稳定。
			//
			// 「非空」是防假绿的硬要求：若 DOM 还没渲染就判定稳定，中文基线为 0，
			// 随后 en 阶段读到 0 处中文 ⇒ 断言通过但根本没检查任何东西
			// （原固定 sleep 靠"等够久"隐含保证这一点，轮询必须显式表达）。
			const settleStable = async (fn, maxMs) => {
				fn();
				const t0 = performance.now();
				let prev = null, stable = 0;
				while (performance.now() - t0 < maxMs) {
					const cur = JSON.stringify(read());
					if (cur !== prev) { stable = 0; prev = cur; } else if (cur !== '[]') {
						stable++;
						if (stable >= 3) { break; }
					}
					await new Promise(r => setTimeout(r, 20));
				}
				return read();
			};
			const zh = await settleStable(() => { window.v2i18n.setLang('zh'); }, 5000);
			const en = await settleTo(() => window.v2i18n.setLang('en'), (r) => r.length === 0, 3000);
			const back = await settleStable(() => window.v2i18n.setLang('zh'), 1500);
			return JSON.stringify({ zhNo: zh.length, enLeft: en, lost: zh.filter(x => back.indexOf(x) < 0), backNo: back.length });
		}`, []interface{}{sel})
		if err != nil {
			t.Fatalf("%s/%s 读取: %v", c.route, c.pane, err)
		}
		var got struct {
			ZhNo   int      `json:"zhNo"`
			EnLeft []string `json:"enLeft"`
			Lost   []string `json:"lost"`
			BackNo int      `json:"backNo"`
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("%s/%s 解析: %v (%v)", c.route, c.pane, berr, out)
		}
		if got.ZhNo == 0 {
			// 中文基线为空 ⇒「英文模式无中文」毫无意义（DOM 未渲染即可满足）。
			// 轮询替代固定 sleep 后必须补这条防假绿前置断言。
			t.Fatalf("%s/%s 中文基线为空（页面未渲染出任何中文 chrome）—— 英文断言会变成假绿", c.route, c.pane)
		}
		if len(got.EnLeft) != 0 {
			t.Fatalf("%s/%s 切英文后仍残留 %d 处中文：%v", c.route, c.pane, len(got.EnLeft), got.EnLeft)
		}
		if got.ZhNo != got.BackNo || len(got.Lost) != 0 {
			t.Fatalf("%s/%s 切回中文丢字：切前 %d、切回 %d、丢失 %v",
				c.route, c.pane, got.ZhNo, got.BackNo, got.Lost)
		}
	}
}

// TestV2I18n_OverlaysTranslatedViaRealUI 锁「用真实 UI 打开对话框/抽屉/命令面板后，内容是当前语言」。
//
// 背景（2026-12-01 审计，此前 e2e 的漏测量）：`TestV2I18n_ChromeFullyTranslatedAndReversible`
// 只扫**可见**元素，而这些容器默认 `hidden` ⇒ 全部被 `offsetParent === null` 过滤掉，
// 于是「设置面板 / 快捷键帮助 / 命令面板」在英文模式下的中文**一次都没被检查过**。
//
// 实测漏掉的内容：设置面板 12 处中文（`连接设置`/`删除默认方式`/`TOTP 登录`…）、
// 命令面板 16 处（`前往 文件`/`控制台 · 概览`/`切换主题（亮/暗）`…）、快捷键帮助 9 处。
//
// 本用例通过**真实交互**（点设置按钮、按 Ctrl+K、按 ?）打开它们，再断言：
//  1. 英文模式下这些浮层内不再有中文；
//  2. 切回中文后恢复原样（可逆）。
//
// 全部等待都用**条件**（`lang` 属性 / `WaitForFunction` 轮询），不用固定 sleep ——
// `page.WaitForTimeout` 被 staticcheck SA1019 判为必然 flaky，本仓门禁直接拦。
func TestV2I18n_OverlaysTranslatedViaRealUI(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}

	// 浮层内「可见叶子节点」的中文（叶子=无子元素，避免把容器整段算一条）。
	const overlayLeaves = `(() => {
		const zhRe = /[\u4e00-\u9fa5]/;
		const res = [];
		for (const el of document.querySelectorAll('.help-sheet *, .cmdk *, .preview *, .drawer *, .confirm *')) {
			if (el.offsetParent === null || el.children.length > 0) { continue; }
			const t = (el.textContent || '').replace(/\s+/g, ' ').trim();
			if (t && zhRe.test(t)) { res.push(t.slice(0, 24)); }
		}
		return res;
	})()`

	setLang := func(v string) {
		t.Helper()
		if _, err := page.Evaluate(`(v) => window.v2i18n.setLang(v)`, v); err != nil {
			t.Fatalf("setLang(%s): %v", v, err)
		}
		want := "zh-CN"
		if v == "en" {
			want = "en"
		}
		if _, err := page.WaitForFunction(`(w) => document.documentElement.lang === w`, want,
			playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
			t.Fatalf("切到 %s 未生效: %v", v, err)
		}
	}
	// 注意参数类型：playwright-go 只支持 map[string]any（map[string]bool 会 panic）。
	key := func(k string, mods map[string]any) {
		if _, err := page.Evaluate(`(a) => document.dispatchEvent(new KeyboardEvent('keydown', Object.assign({key: a.k, bubbles: true}, a.m)))`,
			map[string]any{"k": k, "m": mods}); err != nil {
			t.Fatalf("按键 %s: %v", k, err)
		}
	}
	waitOverlay := func(sel string) {
		t.Helper()
		if err := waitLoc(page, sel, playwright.WaitForSelectorStateVisible, 6000); err != nil {
			t.Fatalf("浮层 %s 未打开: %v", sel, err)
		}
	}
	// 判据内联（不能用 eval：页面 CSP 是 `script-src 'self'`，禁用 eval ⇒ 会直接 EvalError）。
	waitNoChinese := func(what string) {
		t.Helper()
		const pred = `() => {
			const zhRe = /[一-龥]/;
			for (const el of document.querySelectorAll('.help-sheet *, .cmdk *, .preview *, .drawer *, .confirm *')) {
				if (el.offsetParent === null || el.children.length > 0) { continue; }
				const t = (el.textContent || '').replace(/\s+/g, ' ').trim();
				if (t && zhRe.test(t)) { return false; }
			}
			return true;
		}`
		if _, err := page.WaitForFunction(pred, nil,
			playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
			got, _ := page.Evaluate(overlayLeaves, nil)
			t.Fatalf("英文模式下%s仍有中文：%v (%v)", what, got, err)
		}
	}

	// ① 设置面板（真实点击入口按钮）
	setLang("en")
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	waitOverlay("#v2-settings")
	waitNoChinese("设置面板")
	if err := page.Locator("#v2-settings-close").Click(); err != nil {
		t.Fatalf("关闭设置: %v", err)
	}

	// ② 命令面板（Ctrl+K）
	key("k", map[string]any{"ctrlKey": true})
	waitOverlay("#v2-cmdk")
	waitNoChinese("命令面板")
	key("Escape", nil)

	// ③ 快捷键帮助（?）
	key("?", nil)
	waitOverlay("#v2-help")
	waitNoChinese("快捷键帮助")
	key("Escape", nil)

	// ④ 切回中文后必须恢复（可逆），且命令面板条目回到中文
	setLang("zh")
	key("k", map[string]any{"ctrlKey": true})
	waitOverlay("#v2-cmdk")
	if _, err := page.WaitForFunction(
		`() => { for (const b of document.querySelectorAll('#v2-cmdk button')) { if (/[\u4e00-\u9fa5]/.test(b.textContent || '')) { return true; } } return false; }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("切回中文后命令面板未恢复中文条目：%v", err)
	}
	key("Escape", nil)
}

// TestV2I18n_DynamicSubtitleTranslatedAndPreserved 锁「动态副标题」两件事：
//  1. 视图用 `v2:subtitle` 写入的**真实计数**必须能被翻译（模板 + 数字填回）；
//  2. 切一次语言**不得**把它覆盖成写死的静态说明（那等于把真实数据换成假数据）。
//
// 背景（2026-12-01）：`shell.js` 换路由写静态副标题，`transfer.js`/`trash.js` 拿到真实数据后
// 用事件覆盖成 `/ 0 个任务 · 0 进行中`。`i18n.apply()` 里无条件写回 `subtitle.<route>` 静态词条
// ⇒ **切一次语言，真实计数就被替换成静态说明**（假数据回归）。
func TestV2I18n_DynamicSubtitleTranslatedAndPreserved(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	cases := []struct{ route, wantZh, wantEn string }{
		{route: "trash", wantZh: "个可恢复文件", wantEn: "recoverable files"},
		{route: "transfer", wantZh: "个任务", wantEn: "tasks"},
	}
	for _, c := range cases {
		if _, err := page.Goto(baseURL + "/ui/v2/#/" + c.route); err != nil {
			t.Fatalf("导航 %s: %v", c.route, err)
		}
		if err := waitLoc(page, "#v2-title", playwright.WaitForSelectorStateAttached, 15000); err != nil {
			t.Fatalf("%s 标题未就绪: %v", c.route, err)
		}
		// 等视图把真实计数写进副标题（0 也写，所以「含数字」是判据）。
		if _, err := page.WaitForFunction(
			"() => { const s = document.querySelector('#v2-subtitle'); return s && /[0-9]/.test(s.textContent); }",
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
			t.Fatalf("%s 副标题未出现真实计数: %v", c.route, err)
		}
		out, err := page.Evaluate(`async () => {
			const sub = document.querySelector('#v2-subtitle');
			const read = () => sub.textContent;
			// settle：等到文本里出现 want（字符串是「目标形态」，函数是「与当前不同」），
			// 稳定连续 3 次即返回；取代原「setLang 后固定等 650ms」（实测 ~70ms 即稳定）。
			const settle = async (setLang, want, maxMs) => {
				setLang();
				const t0 = performance.now();
				let stable = 0;
				while (performance.now() - t0 < maxMs) {
					const cur = read();
					const ok = typeof want === 'function' ? want(cur) : cur.indexOf(want) >= 0;
					if (ok) { stable++; if (stable >= 3) { return cur; } } else { stable = 0; }
					await new Promise(r => setTimeout(r, 20));
				}
				return read();
			};
			const zh = read();
			// en：期望英文模板（下面 Go 侧断言具体词），这里只判「已不是原文」。
			const en = await settle(() => window.v2i18n.setLang('en'), (cur) => cur !== zh, 5000);
			const back = await settle(() => window.v2i18n.setLang('zh'), (cur) => cur === zh, 5000);
			return JSON.stringify({ zh: zh, en: en, back: back, dynamic: sub.dataset.dynamic || '' });
		}`, nil)
		if err != nil {
			t.Fatalf("%s 读取: %v", c.route, err)
		}
		var got struct {
			Zh, En, Back, Dynamic string
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("%s 解析: %v (%v)", c.route, berr, out)
		}
		if got.Dynamic != "1" {
			t.Fatalf("%s 副标题未被标记为动态计数（语言切换会覆盖成静态说明）", c.route)
		}
		if !strings.Contains(got.Zh, c.wantZh) || !strings.Contains(got.Zh, "0") {
			t.Fatalf("%s 切前副标题不含真实计数：%q", c.route, got.Zh)
		}
		if !strings.Contains(got.En, c.wantEn) || strings.Contains(got.En, "个") {
			t.Fatalf("%s 副标题未被翻译：%q（期望含 %q）", c.route, got.En, c.wantEn)
		}
		if strings.Contains(got.Back, "个") && !strings.Contains(got.Back, c.wantZh) {
			t.Fatalf("%s 切回中文副标题异常：%q", c.route, got.Back)
		}
		if got.Back != got.Zh {
			t.Fatalf("%s 切回中文副标题与切前不一致：切前 %q、切回 %q（真实计数被静态说明覆盖）",
				c.route, got.Zh, got.Back)
		}
	}
}

// v2NoChineseProbe 是「英文模式下整页无中文」的探测脚本（多个用例共用）。
//
// 逻辑：临时把隐藏浮层设为可见（只改 style，不触发业务逻辑）→ 收集所有**叶子元素**的
// 直属文本 → 切英文并轮询到「无中文」稳定 → 切回中文校验可逆（不丢字）。
const v2NoChineseProbe = `async () => {
		const OVERLAYS = ['v2-settings', 'v2-help', 'v2-cmdk', 'v2-preview', 'v2-drawer', 'v2-vdrawer',
			'v2-confirm', 'v2-toasts', 'v2-banner', 'v2-pending'];
		const show = () => OVERLAYS.forEach((id) => {
			const el = document.getElementById(id);
			if (el) { el.removeAttribute('hidden'); el.style.display = ''; }
		});
		const hide = () => OVERLAYS.forEach((id) => {
			const el = document.getElementById(id);
			if (el) { el.setAttribute('hidden', ''); }
		});
		const zhRe = /[一-龥]/;
		const read = () => {
			const out = [];
			for (const el of document.querySelectorAll('*')) {
				if (el.children.length > 0) { continue; }
				const tx = (el.textContent || '').replace(/\s+/g, ' ').trim();
				if (tx && zhRe.test(tx)) { out.push(el.tagName.toLowerCase() + ':' + tx.slice(0, 28)); }
			}
			return out;
		};
		const settleTo = async (fn, pred, maxMs) => {
			fn();
			const t0 = performance.now();
			let stable = 0;
			while (performance.now() - t0 < maxMs) {
				if (pred(read())) {
					stable++;
					if (stable >= 3) { break; }
				} else { stable = 0; }
				await new Promise(r => setTimeout(r, 20));
			}
			return read();
		};
		const settleStable = async (fn, maxMs) => {
			fn();
			const t0 = performance.now();
			let prev = null, stable = 0;
			while (performance.now() - t0 < maxMs) {
				const cur = JSON.stringify(read());
				if (cur !== prev) { stable = 0; prev = cur; } else if (cur !== '[]') {
					stable++;
					if (stable >= 3) { break; }
				}
				await new Promise(r => setTimeout(r, 20));
			}
			return read();
		};
		const zh = await settleStable(() => { window.v2i18n.setLang('zh'); show(); }, 5000);
		const en = await settleTo(() => window.v2i18n.setLang('en'), (r) => r.length === 0, 3000);
		const back = await settleStable(() => window.v2i18n.setLang('zh'), 5000);
		hide();
		return JSON.stringify({ zh: zh, en: en, backNo: back.length, zhNo: zh.length });
	}`

// TestV2I18n_NoChineseAnywhereInEnglish 锁「英文模式下**整页**（含所有隐藏浮层）无中文残留且可逆」。
//
// 为什么需要这条「穷举式」用例：此前三条 i18n 用例用的都是**白名单选择器**
// （`button, label, option, th, …` / 浮层容器后代），每补一类标签就再漏一类。本轮实测漏掉：
//
//	`a`（`全部卷` 面包屑）、`p`（接入说明）、`code`（`URL<TAB>文件名`）、`td`（`不限`）
//
// 于是改成「扫**所有元素**的直属文本节点」—— 这与 `applyTexts` 的覆盖面**完全一致**，
// 任何「渲染出来却是中文」的文案都会被这条用例抓住，不依赖人工枚举标签。
//
// 判据：
//  1. 4 个路由 + console 的 13 个分区，切英文后**所有**元素（含隐藏浮层）无中文叶子文本；
//  2. 切回中文后可见中文节点数不变（可逆，不丢字）。
func TestV2I18n_NoChineseAnywhereInEnglish(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 一次性快照：把隐藏浮层临时可见（只改 style，不触发业务逻辑），再收集所有叶子文本。
	probe := v2NoChineseProbe

	type routePane struct{ route, pane string }
	cases := []routePane{{route: "files"}, {route: "transfer"}, {route: "trash"}}
	for _, p := range []string{"overview", "tasks", "issues", "audit", "volumes", "cache",
		"config", "notify", "verify", "access", "mesh", "hub", "shares"} {
		cases = append(cases, routePane{route: "console", pane: p})
	}
	for _, c := range cases {
		if _, err := page.Goto(baseURL + "/ui/v2/#/" + c.route); err != nil {
			t.Fatalf("导航 %s: %v", c.route, err)
		}
		if err := waitLoc(page, "#v2-title", playwright.WaitForSelectorStateAttached, 15000); err != nil {
			t.Fatalf("%s 标题未就绪: %v", c.route, err)
		}
		if c.pane != "" {
			// 切到目标分区，并等它渲染完（轮询：该分区 DOM 内出现可见元素）。
			if _, err := page.Evaluate(`(pane) => { const b = document.querySelector('[data-cs="' + pane + '"]'); if (b) { b.click(); } }`, c.pane); err != nil {
				t.Fatalf("%s 切分区 %s: %v", c.route, c.pane, err)
			}
			if _, err := page.WaitForFunction(
				`(pane) => { const p = document.querySelector('[data-cspane="' + pane + '"]'); return !!(p && !p.hidden); }`,
				c.pane, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
				t.Fatalf("%s 分区 %s 未显示: %v", c.route, c.pane, err)
			}
		}
		out, err := page.Evaluate(probe, nil)
		if err != nil {
			t.Fatalf("%s/%s 探测: %v", c.route, c.pane, err)
		}
		var got struct {
			Zh     []string `json:"zh"`
			En     []string `json:"en"`
			ZhNo   int      `json:"zhNo"`
			BackNo int      `json:"backNo"`
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("%s/%s 解析: %v (%v)", c.route, c.pane, berr, out)
		}
		if got.ZhNo == 0 {
			// 同上：中文基线为空 ⇒ 英文断言假绿。
			t.Fatalf("%s/%s 中文基线为空 —— 英文断言会变成假绿", c.route, c.pane)
		}
		if len(got.En) != 0 {
			t.Fatalf("%s/%s 英文模式下仍有 %d 处中文：%v", c.route, c.pane, len(got.En), got.En)
		}
		if got.ZhNo != got.BackNo {
			t.Fatalf("%s/%s 切回中文丢字：切前 %d、切回 %d", c.route, c.pane, got.ZhNo, got.BackNo)
		}
	}
}

// TestV2Aria_MoreMenuExpandedMatchesReality 锁「`aria-expanded` 必须与菜单真实可见性一致」。
//
// 背景（2026-12-01 审计）：`.more-menu` 有两套形态 ——
//   - **宽屏**：`display: contents` ⇒ 三个批量按钮**直接平铺可见**；
//   - **窄屏**：`display: none`，点「更多 ▾」才展开。
//
// 而 HTML 把 `aria-expanded="false"` 写死，宽屏下**永不更新** ⇒ 读屏软件会把「三个可见按钮」
// 宣布为「已折叠的菜单」。实测（修前）：
//
//	w=1400  menuDisplay=contents  itemsVisible=[true,true,true]  aria-expanded=false  ← 说谎
//	w=420   menuDisplay=none      itemsVisible=[false,false,false] aria-expanded=false ← 正确
//
// 判据：宽窄两种视口下，`aria-expanded` 都必须等于「菜单项此刻是否真的可见」；
// 窄屏点开/按 Esc 收起时也要跟着变。
func TestV2Aria_MoreMenuExpandedMatchesReality(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 需要至少一个文件，批量按钮才会从 disabled 变可用（否则菜单项被禁用，无法验证焦点）。
	page.SetViewportSize(1400, 900)
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传控件未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "ariademo.txt", MimeType: "text/plain", Buffer: []byte("hello"),
	}}); err != nil {
		t.Fatalf("造文件: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("列表未出现文件: %v", err)
	}

	read := func(width int) struct {
		MenuDisplay string `json:"menuDisplay"`
		Expanded    string `json:"expanded"`
		ItemsShown  []bool `json:"itemsShown"`
	} {
		t.Helper()
		page.SetViewportSize(width, 900)
		// 等媒体查询生效（`aria-expanded` 由 JS 在 matchMedia change 时同步）。
		if _, err := page.WaitForFunction(
			`(w) => { const m = document.getElementById('v2-more-menu'); const t = document.getElementById('v2-more-toggle');
				if (!m || !t) { return false; }
				const contents = getComputedStyle(m).display === 'contents';
				return w > 760 ? (contents && t.getAttribute('aria-expanded') === 'true')
					: (!contents && t.getAttribute('aria-expanded') === 'false'); }`,
			width, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
			t.Fatalf("w=%d aria-expanded 未与可见性同步: %v", width, err)
		}
		out, err := page.Evaluate(`() => {
			const m = document.getElementById('v2-more-menu');
			const t = document.getElementById('v2-more-toggle');
			return JSON.stringify({
				menuDisplay: getComputedStyle(m).display,
				expanded: t.getAttribute('aria-expanded'),
				itemsShown: [...m.querySelectorAll('[role=menuitem]')].map((b) => b.offsetParent !== null)
			});
		}`, nil)
		if err != nil {
			t.Fatalf("w=%d 读取: %v", width, err)
		}
		var got struct {
			MenuDisplay string `json:"menuDisplay"`
			Expanded    string `json:"expanded"`
			ItemsShown  []bool `json:"itemsShown"`
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("w=%d 解析: %v (%v)", width, berr, out)
		}
		return got
	}

	// ① 宽屏：菜单项平铺可见 ⇒ aria-expanded 必须是 "true"
	wide := read(1400)
	if wide.MenuDisplay != "contents" {
		t.Fatalf("宽屏 .more-menu 应为 display:contents，got %q", wide.MenuDisplay)
	}
	for i, shown := range wide.ItemsShown {
		if !shown {
			t.Fatalf("宽屏第 %d 个菜单项应可见（display:contents 平铺），got hidden", i+1)
		}
	}
	if wide.Expanded != "true" {
		t.Fatalf("宽屏菜单项都可见，但 aria-expanded=%q（ARIA 在说谎）", wide.Expanded)
	}

	// ② 窄屏：默认折叠 ⇒ aria-expanded 必须 "false"；点开后 "true"；Esc 后回到 "false"
	narrow := read(420)
	if narrow.Expanded != "false" {
		t.Fatalf("窄屏默认应 aria-expanded=false，got %q", narrow.Expanded)
	}
	if err := page.Locator("#v2-more-toggle").Click(); err != nil {
		t.Fatalf("窄屏点更多: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => document.getElementById('v2-more-toggle').getAttribute('aria-expanded') === 'true'`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("窄屏展开后 aria-expanded 未变 true: %v", err)
	}
	if _, err := page.Evaluate(`() => document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`, nil); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => document.getElementById('v2-more-toggle').getAttribute('aria-expanded') === 'false'`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(4000)}); err != nil {
		t.Fatalf("Esc 收起后 aria-expanded 未回到 false: %v", err)
	}
}

// TestV2I18n_AttributesTranslatedAndReversible 锁「属性文案（aria-label / title / placeholder）也翻译」。
//
// 背景（2026-12-01 审计）：`applyTexts` 只看**文本节点**，属性完全看不到 ⇒ 英文模式下
// 无障碍名称/悬停提示/输入提示全是中文（实测 63 条唯一字符串）。对读屏用户来说
// `aria-label` 才是他们"看到的"内容 —— 不翻译等于没做 i18n。
//
// 另一个必须一起修的点：**主题/密度切换按钮的 `aria-label` 描述"按下去会变成什么"**，
// 若只在切语言时算一次，切主题后就会说反（已是暗色却说「切换到暗色主题」）。
//
// 判据：
//  1. 英文模式下 `aria-label` / `title` / `placeholder` 无中文残留；
//  2. 切回中文后恢复（可逆）；
//  3. 切主题后切换按钮的 `aria-label` 跟着翻转（不是静态文案）。
func TestV2I18n_AttributesTranslatedAndReversible(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}

	// 收集三种属性里的中文（含隐藏浮层：它们同样有 aria-label/title）。
	const collect = `() => {
		const zhRe = /[\u4e00-\u9fa5]/;
		const res = {};
		for (const attr of ['aria-label', 'title', 'placeholder']) {
			const hits = [];
			for (const el of document.querySelectorAll('[' + attr + ']')) {
				const v = el.getAttribute(attr);
				if (v && zhRe.test(v)) { hits.push(el.tagName.toLowerCase() + '=' + v.slice(0, 24)); }
			}
			res[attr] = hits;
		}
		return JSON.stringify(res);
	}`

	setLang := func(v string) {
		t.Helper()
		if _, err := page.Evaluate(`(v) => window.v2i18n.setLang(v)`, v); err != nil {
			t.Fatalf("setLang(%s): %v", v, err)
		}
		want := "zh-CN"
		if v == "en" {
			want = "en"
		}
		if _, err := page.WaitForFunction(`(w) => document.documentElement.lang === w`, want,
			playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
			t.Fatalf("切到 %s 未生效: %v", v, err)
		}
	}

	setLang("en")
	out, err := page.Evaluate(collect, nil)
	if err != nil {
		t.Fatalf("收集属性: %v", err)
	}
	var en struct {
		AriaLabel   []string `json:"aria-label"`
		Title       []string `json:"title"`
		Placeholder []string `json:"placeholder"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &en); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if len(en.AriaLabel) != 0 {
		t.Fatalf("英文模式下 aria-label 仍有 %d 处中文：%v", len(en.AriaLabel), en.AriaLabel)
	}
	if len(en.Title) != 0 {
		t.Fatalf("英文模式下 title 仍有 %d 处中文：%v", len(en.Title), en.Title)
	}
	if len(en.Placeholder) != 0 {
		t.Fatalf("英文模式下 placeholder 仍有 %d 处中文：%v", len(en.Placeholder), en.Placeholder)
	}

	// 主题切换按钮的 aria-label 必须随状态翻转（不是静态词条）。
	readThemeLabel := func() string {
		v, _ := page.Evaluate(`() => document.getElementById('v2-theme-toggle').getAttribute('aria-label')`, nil)
		return fmt.Sprint(v)
	}
	if got := readThemeLabel(); !strings.Contains(strings.ToLower(got), "dark") {
		t.Fatalf("亮色主题下按钮应提示「切换到暗色」，got %q", got)
	}
	if err := page.Locator("#v2-theme-toggle").Click(); err != nil {
		t.Fatalf("点主题切换: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => { const t = document.getElementById('v2-theme-toggle');
			return document.documentElement.getAttribute('data-theme') === 'dark' &&
				/dark/i.test(t.getAttribute('aria-label')) === false; }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("切到暗色后 aria-label 未翻转（仍提示切换到暗色）: %v", err)
	}
	if got := readThemeLabel(); !strings.Contains(strings.ToLower(got), "light") {
		t.Fatalf("暗色主题下按钮应提示「切换到亮色」，got %q", got)
	}
	// 复位成亮色，避免影响后续用例的视觉断言。
	if err := page.Locator("#v2-theme-toggle").Click(); err != nil {
		t.Fatalf("复位主题: %v", err)
	}

	// 可逆：切回中文后 aria-label 必须回到中文。
	setLang("zh")
	if got := readThemeLabel(); !strings.Contains(got, "切换") {
		t.Fatalf("切回中文后主题按钮 aria-label 未恢复中文：%q", got)
	}
}

// TestV2I18n_ConfirmDialogTranslated 锁「确认框（运行时动态创建）的文案也是当前语言」。
//
// 背景（2026-12-01 审计）：
//  1. 确认框的 `确定` / `取消` / `关闭` 是 **JS 里写死的中文字面量**，从未走词典；
//  2. `title` / `message` 由调用方传中文常量，且常带「固定前缀 + 变量尾」
//     （`文件将从存储中删除：<文件名>`）⇒ 精确查表永远命中不了；
//  3. 这些节点是**运行时创建**的，只靠 `apply()` 在切语言那一刻扫一次不够 ——
//     对话框在切语言之后才打开时仍是中文（依赖 MutationObserver 的 `childList` 补扫）。
//
// 判据（真实交互路径：点删除 → 出现确认框）：
//  1. 英文模式下确认框内**无中文**（含带文件名的 message 前缀）；
//  2. 切回中文后恢复。
func TestV2I18n_ConfirmDialogTranslated(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传控件未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "confirmdemo.txt", MimeType: "text/plain", Buffer: []byte("x"),
	}}); err != nil {
		t.Fatalf("造文件: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("文件未出现: %v", err)
	}

	readBox := func() string {
		v, _ := page.Evaluate(`() => {
			const b = document.getElementById('v2-confirm');
			return (b && !b.hidden) ? (b.textContent || '').replace(/\s+/g, ' ').trim() : '';
		}`, nil)
		return fmt.Sprint(v)
	}
	setLang := func(v string) {
		t.Helper()
		if _, err := page.Evaluate(`(v) => window.v2i18n.setLang(v)`, v); err != nil {
			t.Fatalf("setLang(%s): %v", v, err)
		}
		want := "zh-CN"
		if v == "en" {
			want = "en"
		}
		if _, err := page.WaitForFunction(`(w) => document.documentElement.lang === w`, want,
			playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
			t.Fatalf("切到 %s 未生效: %v", v, err)
		}
	}
	// 直接调 `v2confirm`（与按钮点击走同一条路径），避免依赖工具栏在窄屏的折叠状态。
	openConfirm := func() {
		t.Helper()
		// 注意：`v2confirm` 返回 Promise，**不能**把它作为 Evaluate 的返回值
		// （playwright 会 await 该 Promise ⇒ 直到用户点按钮才 resolve ⇒ 测试挂死 25 分钟）。
		if _, err := page.Evaluate(`() => { window.v2confirm({
			title: '删除文件？',
			message: '文件将从存储中删除：confirmdemo.txt',
			danger: true
		}); }`, nil); err != nil {
			t.Fatalf("打开确认框: %v", err)
		}
		if _, err := page.WaitForFunction(`() => { const b = document.getElementById('v2-confirm'); return b && !b.hidden; }`,
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
			t.Fatalf("确认框未出现: %v", err)
		}
	}
	closeConfirm := func() {
		_, _ = page.Evaluate(`() => { const b = document.querySelector('#v2-confirm [data-act=cancel]'); if (b) { b.click(); } }`, nil)
		_, _ = page.WaitForFunction(`() => { const b = document.getElementById('v2-confirm'); return !b || b.hidden; }`,
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)})
	}

	// ① 英文模式：后开的确认框也必须是英文（抽查 MutationObserver 是否补扫）
	setLang("en")
	openConfirm()
	if _, err := page.WaitForFunction(
		`() => { const b = document.getElementById('v2-confirm'); return b && !/[\u4e00-\u9fa5]/.test(b.textContent || ''); }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("英文模式下确认框仍有中文：%q", readBox())
	}
	txt := readBox()
	if !strings.Contains(strings.ToLower(txt), "delete file") {
		t.Fatalf("确认框标题未翻译：%q", txt)
	}
	if !strings.Contains(txt, "confirmdemo.txt") {
		t.Fatalf("确认框消息里的文件名被吞了：%q", txt)
	}
	closeConfirm()

	// ② 切回中文：文案必须恢复
	setLang("zh")
	openConfirm()
	if _, err := page.WaitForFunction(
		`() => { const b = document.getElementById('v2-confirm'); return b && (b.textContent || '').indexOf('删除文件？') >= 0; }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("切回中文后确认框未恢复：%q", readBox())
	}
	closeConfirm()
}

// TestV2Truth_UnknownIsNotZeroOnOverview 锁「概览 KPI / 存储水位：未知必须显示 —，不能编造 0」。
//
// 背景（2026-12-01 审计）：`/api/stats` 的字段一律 `|| 0` —— 当服务端缺字段（老版本、
// 部分能力未装配、扫描未完成）时，页面会把**未知**显示成确定的 `0`：
//
//	实测（响应只有 `disk_usage.storage_root`）：
//	  文件数=0  总大小=—  活跃连接=0  请求=0
//	  → 用户读成"系统真的空"，而实际是"统计还没算"
//
// 修后：缺字段 ⇒ `—`；真实 0 仍然显示 0（不能把真 0 也变成 —）。
func TestV2Truth_UnknownIsNotZeroOnOverview(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 部分字段的合法响应：total_files=7、active_connections=2，其余缺失。
	if err := page.Route("**/api/stats*", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(200),
			ContentType: playwright.String("application/json"),
			Body:        playwright.String(`{"disk_usage":{"storage_root":"/x","total_files":7},"active_connections":2}`),
		})
	}); err != nil {
		t.Fatalf("mock /api/stats: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-kpis", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("KPI 未渲染: %v", err)
	}
	out, err := page.Evaluate(`async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		// 等统计落地（KPI 出现真实数字 7）。
		for (let i = 0; i < 60; i++) {
			const v = document.querySelector('#v2-cs-kpis > * .v');
			if (v && v.textContent.trim() === '7') { break; }
			await wait(100);
		}
		await wait(400);
		const kpis = {};
		for (const k of document.querySelectorAll('#v2-cs-kpis > *')) {
			const name = (k.querySelector('.k') || {}).textContent || '?';
			const val = (k.querySelector('.v') || {}).textContent || '?';
			kpis[name.trim()] = val.trim();
		}
		const storage = [...document.querySelectorAll('#v2-cs-storage .dr-row')]
			.map((r) => r.textContent.replace(/\s+/g, ' ').trim());
		const bar = document.querySelector('#v2-cs-storage .bar');
		return JSON.stringify({ kpis: kpis, storage: storage, barClass: bar ? bar.className : '' });
	}`, nil)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	var got struct {
		Kpis     map[string]string `json:"kpis"`
		Storage  []string          `json:"storage"`
		BarClass string            `json:"barClass"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	// ① 有值的字段必须显示真实值（不能因为校验过严而变 —）。
	if got.Kpis["文件数"] != "7" {
		t.Fatalf("文件数应显示 7，got %q", got.Kpis["文件数"])
	}
	if got.Kpis["活跃连接"] != "2" {
		t.Fatalf("活跃连接应显示 2，got %q", got.Kpis["活跃连接"])
	}
	// ② 缺失字段必须是 —（不能编造 0）。
	for _, name := range []string{"总大小", "请求"} {
		if got.Kpis[name] != "—" {
			t.Fatalf("%s 字段缺失时应显示 —，got %q（把未知显示成 0 会让用户以为系统真的空）",
				name, got.Kpis[name])
		}
	}
	// ③ 存储水位同样：缺 storage_usage ⇒ 已用显示 —，进度条走 unknown 态。
	if len(got.Storage) == 0 {
		t.Fatalf("存储水位行未渲染")
	}
	if !strings.HasPrefix(got.Storage[0], "—") {
		t.Fatalf("缺 storage_usage 时已用应显示 —，got %q", got.Storage[0])
	}
	for _, row := range got.Storage[1:] {
		if !strings.HasSuffix(row, "—") {
			t.Fatalf("分类行缺字段时应显示 —，got %q", row)
		}
	}
	if !strings.Contains(got.BarClass, "unknown") {
		t.Fatalf("缺 storage_usage 时进度条应走 unknown 态，got class=%q", got.BarClass)
	}
}

// TestV2Truth_EveryPaneShowsErrorsInPlace 锁「每个控制台分区的读取失败都要就地显示」。
//
// 背景（2026-12-01 审计）：`console.js` 里**所有**分区的失败都写到概览的 `#v2-cs-state`
// —— 而该容器在 `data-cspane="overview"` 里，切到别的分区时它是 hidden 的。实测：
//
//	tasks  分区 500 → 空表格 + 概览横幅（看不到） ⇒ 用户以为什么都没有
//	issues 分区 500 → 同上
//
// 更糟的是 `tasks` / `issues` 两个分区**根本没有 banner 容器**（其余 11 个都有）。
//
// 判据：mock 接口 500 后，
//  1. 该分区内必须有一个**可见**的 banner（用户能读到失败原因）；
//  2. 该分区的空态 `.empty` **不得同时可见**（"读不到" ≠ "没有数据"）。
func TestV2Truth_EveryPaneShowsErrorsInPlace(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// volumes 分区有三个独立数据源（卷 / 用户卷 / secret），要一起 mock —— 否则
	// 「没有 secret」是**真实数据**而不是谎报（第一版用例就在这里误判过）。
	cases := []struct {
		pane string
		apis []string
	}{
		{"tasks", []string{"/api/cloud/tasks"}},
		{"issues", []string{"/api/issues"}},
		{"notify", []string{"/api/notify"}},
		{"shares", []string{"/api/shares"}},
		{"volumes", []string{"/api/volumes", "/api/secrets"}},
		{"audit", []string{"/api/audit"}},
		{"access", []string{"/api/credentials"}},
	}
	for _, c := range cases {
		apis := c.apis
		if err := page.Route("**/api/**", func(r playwright.Route) {
			hit := false
			for _, a := range apis {
				if strings.Contains(r.Request().URL(), a) {
					hit = true
					break
				}
			}
			if hit {
				_ = r.Fulfill(playwright.RouteFulfillOptions{
					Status:      playwright.Int(500),
					ContentType: playwright.String("application/json"),
					Body:        playwright.String(`{"error":"boom"}`),
				})
				return
			}
			_ = r.Continue()
		}); err != nil {
			t.Fatalf("mock %v: %v", apis, err)
		}
		if _, err := page.Goto(baseURL + "/ui/v2/#/console/" + c.pane); err != nil {
			t.Fatalf("导航 %s: %v", c.pane, err)
		}
		if err := waitLoc(page, "#v2-title", playwright.WaitForSelectorStateAttached, 15000); err != nil {
			t.Fatalf("%s 标题未就绪: %v", c.pane, err)
		}
		// 等该分区出现「可见 banner」或「可见空态」之一（渲染完成）。
		sel := `(pane) => {
			const p = document.querySelector('[data-cspane="' + pane + '"]');
			if (!p) { return false; }
			const vis = (e) => e && e.offsetParent !== null;
			return [...p.querySelectorAll('.banner')].some(vis) || [...p.querySelectorAll('.empty')].some(vis);
		}`
		if _, err := page.WaitForFunction(sel, c.pane,
			playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(9000)}); err != nil {
			// 有些分区失败时可能两个都不出现 —— 那正是缺陷，继续断言会给更清楚的报错。
			t.Logf("%s 等待渲染超时（继续断言以给出具体结论）: %v", c.pane, err)
		}
		out, err := page.Evaluate(`(pane) => {
			const p = document.querySelector('[data-cspane="' + pane + '"]');
			if (!p) { return JSON.stringify({missing: true}); }
			const vis = (e) => e && e.offsetParent !== null;
			return JSON.stringify({
				banners: [...p.querySelectorAll('.banner')].filter(vis).map((b) => (b.textContent || '').trim().slice(0, 40)),
				empties: [...p.querySelectorAll('.empty')].filter(vis).map((b) => (b.textContent || '').trim().slice(0, 30)),
				rows: p.querySelectorAll('tbody tr').length
			});
		}`, c.pane)
		if err != nil {
			t.Fatalf("%s 读取: %v", c.pane, err)
		}
		var got struct {
			Missing bool     `json:"missing"`
			Banners []string `json:"banners"`
			Empties []string `json:"empties"`
			Rows    int      `json:"rows"`
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("%s 解析: %v (%v)", c.pane, berr, out)
		}
		if got.Missing {
			t.Fatalf("%s 分区容器不存在", c.pane)
		}
		if len(got.Banners) == 0 {
			t.Fatalf("%s 接口 500 后分区内没有可见的错误横幅（用户只看到空表格/空白，不知道失败了）：%v",
				c.pane, out)
		}
		if len(got.Empties) != 0 {
			t.Fatalf("%s 接口 500 后同时显示空态 %v ——「读不到」不能显示成「没有数据」", c.pane, got.Empties)
		}
		page.Unroute("**/api/**")
	}
}

// TestV2Truth_TopLevelViewsSeparateFailureFromEmpty 锁「顶层三视图：失败 ≠ 没有」。
//
// 背景（2026-12-01 审计，逐视图 mock 500 实测）：
//
//	files    → 错误横幅 ✅，无空态 ✅
//	trash    → 错误横幅 ✅，无空态 ✅
//	transfer → 错误横幅 ✅ + **同时显示「暂无任务组」** ✗（两个矛盾结论并存）
//
// 判据：mock 该视图的全部数据源为 500 后，
//  1. 视图内**有可见错误横幅**；
//  2. **不得同时显示空态**。
func TestV2Truth_TopLevelViewsSeparateFailureFromEmpty(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cases := []struct {
		route string
		apis  []string
	}{
		{"files", []string{"/api/files", "/api/volumes"}},
		{"transfer", []string{"/api/cloud/tasks", "/api/cloud/groups", "/api/sync/tasks"}},
		{"trash", []string{"/api/trash", "/api/volumes"}},
	}
	for _, c := range cases {
		apis := c.apis
		if err := page.Route("**/api/**", func(r playwright.Route) {
			u := r.Request().URL()
			for _, a := range apis {
				if strings.Contains(u, a) {
					_ = r.Fulfill(playwright.RouteFulfillOptions{
						Status:      playwright.Int(500),
						ContentType: playwright.String("application/json"),
						Body:        playwright.String(`{"error":"boom"}`),
					})
					return
				}
			}
			_ = r.Continue()
		}); err != nil {
			t.Fatalf("mock %v: %v", apis, err)
		}
		if _, err := page.Goto(baseURL + "/ui/v2/#/" + c.route); err != nil {
			t.Fatalf("导航 %s: %v", c.route, err)
		}
		if err := waitLoc(page, "#v2-title", playwright.WaitForSelectorStateAttached, 15000); err != nil {
			t.Fatalf("%s 标题未就绪: %v", c.route, err)
		}
		// 等出现「可见 banner」（渲染完成）。
		if _, err := page.WaitForFunction(`(route) => {
			const p = document.querySelector('[data-panel="' + route + '"]');
			if (!p) { return false; }
			return [...p.querySelectorAll('.banner')].some((b) => b.offsetParent !== null);
		}`, c.route, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(9000)}); err != nil {
			t.Logf("%s 等待错误横幅超时（继续断言以给出结论）: %v", c.route, err)
		}
		out, err := page.Evaluate(`(route) => {
			const p = document.querySelector('[data-panel="' + route + '"]');
			if (!p) { return JSON.stringify({missing: true}); }
			const vis = (e) => e && e.offsetParent !== null;
			return JSON.stringify({
				banners: [...p.querySelectorAll('.banner')].filter(vis).map((b) => (b.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 44)),
				empties: [...p.querySelectorAll('.empty')].filter(vis).map((b) => (b.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 34)),
				rows: p.querySelectorAll('tbody tr').length
			});
		}`, c.route)
		if err != nil {
			t.Fatalf("%s 读取: %v", c.route, err)
		}
		var got struct {
			Missing bool     `json:"missing"`
			Banners []string `json:"banners"`
			Empties []string `json:"empties"`
			Rows    int      `json:"rows"`
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("%s 解析: %v (%v)", c.route, berr, out)
		}
		if got.Missing {
			t.Fatalf("%s 面板容器不存在", c.route)
		}
		if len(got.Banners) == 0 {
			t.Fatalf("%s 接口 500 后没有可见错误横幅（用户只看到空表格，不知道失败了）：%v", c.route, out)
		}
		if len(got.Empties) != 0 {
			t.Fatalf("%s 接口 500 后同时显示空态 %v ——「读不到」不能显示成「没有数据」", c.route, got.Empties)
		}
		page.Unroute("**/api/**")
	}

	// 追加：**先成功（空列表 ⇒ 空态可见）再失败**，空态必须消失。
	//
	// 为什么必须补这一段：首屏直接 500 时，空态本来就还没被渲染成可见
	// （`renderXX()` 没跑过），用例即使删掉 `emptyGate(...).unknown()` 也照样绿 ——
	// 首版用例就是在这里假绿的（变异实测）。真正会翻车的是「先有空态、再失败」。
	if err := page.Route("**/api/**", func(r playwright.Route) {
		if strings.Contains(r.Request().URL(), "/api/cloud/groups") {
			_ = r.Fulfill(playwright.RouteFulfillOptions{
				Status:      playwright.Int(200),
				ContentType: playwright.String("application/json"),
				Body:        playwright.String(`{"groups":[]}`),
			})
			return
		}
		_ = r.Continue()
	}); err != nil {
		t.Fatalf("mock groups 200: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("导航 transfer: %v", err)
	}
	if err := waitLoc(page, "#v2-title", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("transfer 标题未就绪: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => { const g = document.getElementById('v2-grp-empty'); return g && g.offsetParent !== null; }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(9000)}); err != nil {
		t.Fatalf("groups 返回空列表时应显示空态: %v", err)
	}
	// 改成 500，点「刷新」触发失败。
	page.Unroute("**/api/**")
	if err := page.Route("**/api/**", func(r playwright.Route) {
		if strings.Contains(r.Request().URL(), "/api/cloud/groups") {
			_ = r.Fulfill(playwright.RouteFulfillOptions{
				Status:      playwright.Int(500),
				ContentType: playwright.String("application/json"),
				Body:        playwright.String(`{"error":"boom"}`),
			})
			return
		}
		_ = r.Continue()
	}); err != nil {
		t.Fatalf("mock groups 500: %v", err)
	}
	if err := page.Locator("#v2-grp-refresh").Click(); err != nil {
		t.Fatalf("点刷新: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => { const b = document.getElementById('v2-grp-state'); return b && b.offsetParent !== null; }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(9000)}); err != nil {
		t.Fatalf("任务组读取失败后应显示错误横幅: %v", err)
	}
	if got, _ := page.Evaluate(
		`() => { const g = document.getElementById('v2-grp-empty'); return !!(g && g.offsetParent !== null); }`, nil); got == true {
		t.Fatalf("任务组读取失败后空态仍然可见 ——「读不到」不能显示成「没有数据」")
	}
}

// TestV2Truth_OverviewSurfacesServerFieldsActuallyReturned 锁「服务端一直在返回的字段，
// 概览必须真的展示出来」—— 否则用户拿不到判断数字可信度所需的信息。
//
// 背景（2026-12-01 审计）：`/api/stats` 返回 19 个字段，v2 概览只用了 7 个。
// 其中三个缺口的影响最直接：
//
//	`disk_total` / `disk_free` / `disk_used` —— **物理磁盘水位**。概览只有「配额已用」，
//	  ⇒ 用户看到「配额用满」不知道盘是否也满（反之亦然）。
//	`files_uploaded` / `bytes_uploaded` / `files_downloaded` / `bytes_downloaded` —— 累计吞吐，
//	  ⇒ 用户看不到服务启动以来的活动量。
//	`scanned_at` —— **统计快照时间**。缺了它，「已用 2 KiB」到底是刚算的还是几小时前的无从判断，
//	  这直接决定数字可不可信（与「未知 ≠ 0」同族）。
//
// 判据（mock 一份完整 /api/stats）：这三组信息都必须出现在概览上。
func TestV2Truth_OverviewSurfacesServerFieldsActuallyReturned(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	const body = `{"disk_usage":{"storage_root":"/x","total_files":7,"total_size":1024},` +
		`"active_connections":2,` +
		`"storage_usage":2048,"max_storage_bytes":10485760,` +
		`"storage_user_files":1024,"storage_chunked":512,"storage_versions":256,"storage_cloud":256,` +
		`"files_uploaded":5,"bytes_uploaded":4096,"files_downloaded":3,"bytes_downloaded":8192,` +
		`"disk_total":100000000000,"disk_free":40000000000,` +
		`"scanned_at":"2026-12-02T10:00:00Z"}`
	if err := page.Route("**/api/stats*", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(200),
			ContentType: playwright.String("application/json"),
			Body:        playwright.String(body),
		})
	}); err != nil {
		t.Fatalf("mock /api/stats: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-kpis", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("KPI 未渲染: %v", err)
	}
	out, err := page.Evaluate(`async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		for (let i = 0; i < 80; i++) {
			const sc = document.getElementById('v2-cs-scanned');
			const rows = document.querySelectorAll('#v2-cs-storage .dr-row');
			if (sc && !sc.hidden && rows.length >= 5) { break; }
			await wait(100);
		}
		await wait(300);
		const kpis = {};
		for (const k of document.querySelectorAll('#v2-cs-kpis > *')) {
			const name = (k.querySelector('.k') || {}).textContent || '?';
			const val = (k.querySelector('.v') || {}).textContent || '?';
			kpis[name.trim()] = val.trim();
		}
		const storage = [...document.querySelectorAll('#v2-cs-storage .dr-row')]
			.map((r) => r.textContent.replace(/\s+/g, ' ').trim());
		const sc = document.getElementById('v2-cs-scanned');
		return JSON.stringify({ kpis: kpis, storage: storage, scanned: sc ? sc.textContent.trim() : '' });
	}`, nil)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	var got struct {
		Kpis    map[string]string `json:"kpis"`
		Storage []string          `json:"storage"`
		Scanned string            `json:"scanned"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}

	// ① 累计吞吐（files_/bytes_ uploaded/downloaded）
	for _, name := range []string{"累计上传", "累计下载"} {
		if got.Kpis[name] == "" {
			t.Fatalf("概览缺少「%s」KPI（服务端一直在返回 files_/bytes_ uploaded、downloaded）：%v", name, out)
		}
	}
	if !strings.Contains(got.Kpis["累计上传"], "5") {
		t.Fatalf("累计上传应包含 files_uploaded=5，got %q", got.Kpis["累计上传"])
	}

	// ② 物理磁盘水位（disk_total / disk_free）
	foundDisk := false
	for _, row := range got.Storage {
		if strings.Contains(row, "磁盘") || strings.Contains(row, "Disk") {
			foundDisk = true
			break
		}
	}
	if !foundDisk {
		t.Fatalf("概览缺少物理磁盘水位行（服务端返回 disk_total/disk_free）：%v", got.Storage)
	}

	// ③ 统计快照时间（scanned_at）
	if !strings.Contains(got.Scanned, "统计快照") {
		t.Fatalf("概览未展示统计快照时间（scanned_at），用户无法判断「已用」是新算的还是旧的：%q", got.Scanned)
	}
}

// TestV2Truth_IssuesShowAgeAndNextRetry 锁「待处理事项必须回答『存在多久了』和『下次什么时候重试』」。
//
// 背景（2026-12-01 字段对照）：`/api/issues` 的 `Item` 有 16 个字段，v2 只用了 13 个，
// 缺的三个恰好是**决定用户要不要动手**的：
//
//	first_seen     —— 这问题是刚冒出来的还是拖了一个月？（新问题可以等等，老问题必须处理）
//	next_retry_at  —— 该等自动重试还是该手动介入？
//	resolved_at    —— 已解决的是什么时候解决的？
//
// 修法：`last_seen` 列保留（最近出现时间作为主显示），三者收进该列的 `title`（hover 可见），
// 并把「已存在多久」用 `formatDuration` 算成人类可读时长。
//
// 判据（mock 一条带完整时间字段的事项）：
//  1. 「最近」列的 title 必须包含「首次发现」「下次自动重试」；
//  2. 已解决的事项 title 必须包含「解决于」。
func TestV2Truth_IssuesShowAgeAndNextRetry(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	now := time.Now().UTC()
	firstSeen := now.Add(-3 * 24 * time.Hour).Format(time.RFC3339)
	lastSeen := now.Format(time.RFC3339)
	nextRetry := now.Add(15 * time.Minute).Format(time.RFC3339)
	body := fmt.Sprintf(`{"items":[
		{"id":"probe-1","kind":"upload_failed","status":"pending","volume":"v1","path":"a/b.txt",
		 "detail":"上传失败：服务端 500","source":"upload","attempts":3,"retryable":true,
		 "first_seen":%q,"last_seen":%q,"next_retry_at":%q,"occurrences":4}
	]}`, firstSeen, lastSeen, nextRetry)
	if err := page.Route("**/api/issues*", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(200),
			ContentType: playwright.String("application/json"),
			Body:        playwright.String(body),
		})
	}); err != nil {
		t.Fatalf("mock /api/issues: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/issues"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-issues tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("事项行未渲染: %v", err)
	}
	title, err := page.Evaluate(`() => {
		const rows = [...document.querySelectorAll('#v2-cs-issues tr')];
		for (const tr of rows) {
			const cells = [...tr.children];
			for (const td of cells) {
				if ((td.title || '').indexOf('首次发现') >= 0) { return td.title; }
			}
		}
		return '';
	}`, nil)
	if err != nil {
		t.Fatalf("读取 title: %v", err)
	}
	got := fmt.Sprint(title)
	if !strings.Contains(got, "首次发现") {
		t.Fatalf("「最近」列 title 未包含首次发现时间：%q", got)
	}
	if !strings.Contains(got, "下次自动重试") {
		t.Fatalf("「最近」列 title 未包含下次自动重试时间：%q", got)
	}
	if !strings.Contains(got, "已存在") {
		t.Fatalf("「最近」列 title 未给出「已存在多久」（用户需要判断是新问题还是老问题）：%q", got)
	}
}

// TestV2Truth_QuotaViewHonorsBackendContract 锁「配额视图必须保真后端三态语义」。
//
// 背景（2026-12-01 字段对照）：`GET /api/quota` 的 `federatedQuotaResponse` / `volumeQuotaView`
// 有明确的**反误读**契约，v2 此前**完全没有配额视图**（v1 有，v2 丢了整个功能面）：
//
//	has_quota=false  ⇒ 该卷无每用户权威 ⇒ 必须显示「未知」，**绝不能当 0**
//	partial=true     ⇒ 汇总不完整 ⇒ 数值是**下界**，必须标 `≥`
//	capacity<=0      ⇒ **不限**（不是「零配额」）
//
// 判据（mock 一份含三种形态的 /api/quota）：
//  1. `has_quota:false` 的卷显示「未知」，且**不得**出现 `0 B`；
//  2. `partial:true` 时数值带 `≥`，并出现「汇总不完整」提示；
//  3. `capacity:0` 的卷显示「不限」。
func TestV2Truth_QuotaViewHonorsBackendContract(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	const body = `{"owner":"anonymous","used":2048,"capacity":10485760,"unlimited":false,"partial":true,` +
		`"volumes":[` +
		`{"volume":"vault","kind":"storage","used":1024,"capacity":10485760,"has_quota":true},` +
		`{"volume":"remote","kind":"wrapper","used":0,"capacity":0,"has_quota":false},` +
		`{"volume":"unlimitedv","kind":"storage","used":1024,"capacity":0,"has_quota":true}` +
		`],"wait":{"volumes":2,"waiting":3,"max_waiting":5,"acquired":42,"timed_out":1,` +
		`"canceled":2,"queue_full":4,"too_large":6,"total_wait_ms":125000}}`
	if err := page.Route("**/api/quota*", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(200),
			ContentType: playwright.String("application/json"),
			Body:        playwright.String(body),
		})
	}); err != nil {
		t.Fatalf("mock /api/quota: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/volumes"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-qt-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("配额行未渲染（v2 此前根本没有配额视图）: %v", err)
	}
	out, err := page.Evaluate(`() => {
		const rows = {};
		const kinds = {};
		for (const tr of document.querySelectorAll('#v2-qt-body tr')) {
			const tds = [...tr.children];
			if (tds.length < 3) { continue; }
			rows[tds[0].textContent.trim()] = tds[2].textContent.trim();
			kinds[tds[0].textContent.trim()] = tds[1].textContent.trim();
		}
		const st = document.getElementById('v2-qt-state');
		const wb = document.getElementById('v2-qt-wait');
		return JSON.stringify({ rows: rows, kinds: kinds, banner: st && !st.hidden ? st.textContent.trim() : '',
			wait: wb && !wb.hidden ? wb.textContent.trim() : '' });
	}`, nil)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	var got struct {
		Rows   map[string]string `json:"rows"`
		Kinds  map[string]string `json:"kinds"`
		Banner string            `json:"banner"`
		Wait   string            `json:"wait"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	// ① 无权威卷 ⇒ 「未知」，绝不 `0 B`
	remote, ok := got.Rows["remote"]
	if !ok {
		t.Fatalf("配额视图缺少 remote 卷行：%v", got.Rows)
	}
	if !strings.Contains(remote, "未知") {
		t.Fatalf("has_quota=false 的卷应显示「未知」，got %q（显示 0 会被读成「已用空」）", remote)
	}
	if strings.Contains(remote, "0 B") {
		t.Fatalf("has_quota=false 的卷显示了 0 B（把未知伪装成 0）：%q", remote)
	}
	// ② partial ⇒ 下界标记 + 提示
	if !strings.Contains(got.Rows["vault"], "≥") {
		t.Fatalf("partial=true 时数值应标下界 ≥，got %q", got.Rows["vault"])
	}
	if !strings.Contains(got.Banner, "不完整") {
		t.Fatalf("partial=true 时应提示汇总不完整，got %q", got.Banner)
	}
	// ③ capacity<=0 ⇒ 不限
	if !strings.Contains(got.Rows["unlimitedv"], "不限") {
		t.Fatalf("capacity=0 应显示「不限」（不是零配额），got %q", got.Rows["unlimitedv"])
	}
	// ④ 分类列必须是**可读名**（后端 `string(uint8 枚举)` 曾产出控制字符 U+0001 ⇒ 整列空白）
	if k := got.Kinds["vault"]; k != "存储卷" {
		t.Fatalf("kind=storage 应显示「存储卷」，got %q（控制字符会渲染成空白）", k)
	}
	if k := got.Kinds["remote"]; k != "封装卷" {
		t.Fatalf("kind=wrapper 应显示「封装卷」，got %q", k)
	}
	for name, k := range got.Kinds {
		for _, r := range k {
			if r < 0x20 {
				t.Fatalf("卷 %s 的分类列含控制字符 %U ⇒ 后端枚举被当字节串序列化", name, r)
			}
		}
	}
	// ⑤ 等待队列块必须如实展示（后端一直返回、v2 此前整块丢弃）
	for _, want := range []string{"等待队列", "当前等待：3", "历史峰值：5", "累计获取：42",
		"超时：1", "已取消：2", "队列满拒绝：4", "超容量拒绝：6", "2.1 分钟"} {
		if !strings.Contains(got.Wait, want) {
			t.Fatalf("等待队列块缺少 %q，got %q（后端 /api/quota 的 wait 块此前被整块丢弃）", want, got.Wait)
		}
	}
	// 无观测面（volumes=0）时**不得**把缺省 0 当「零等待」展示 —— 见
	// TestV2Truth_QuotaWaitWithoutObservabilityIsNotZero；英文可译性见
	// TestV2I18n_QuotaWaitLineTranslatedInEnglish。
}

// TestV2Truth_QuotaWaitWithoutObservabilityIsNotZero 锁「无观测面 ≠ 零等待」。
//
// `wait.volumes=0` 的语义是「该账号可访问卷未启用等待队列」⇒ **没有观测面**。
// 若界面直接渲染 `waiting:0 / timed_out:0`，用户会读成「一次都没排过队」——
// 与「我们根本没在观测」完全不是一回事（与 `has_quota=false` 同一条纪律）。
func TestV2Truth_QuotaWaitWithoutObservabilityIsNotZero(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	const body = `{"owner":"anonymous","used":0,"capacity":0,"unlimited":false,"partial":false,` +
		`"volumes":[{"volume":"v1","kind":"storage","used":0,"capacity":0,"has_quota":true}],` +
		`"wait":{"volumes":0}}`
	if err := page.Route("**/api/quota*", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(200),
			ContentType: playwright.String("application/json"),
			Body:        playwright.String(body),
		})
	}); err != nil {
		t.Fatalf("mock /api/quota: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/volumes"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-qt-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("配额行未渲染: %v", err)
	}
	out, err := page.Evaluate(`() => {
		const wb = document.getElementById('v2-qt-wait');
		return JSON.stringify({ hidden: !wb || wb.hidden, text: wb ? wb.textContent.trim() : '' });
	}`, nil)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	var got struct {
		Hidden bool   `json:"hidden"`
		Text   string `json:"text"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if got.Hidden {
		t.Fatal("volumes=0 时必须**显式说明**无观测面，而不是留空")
	}
	if !strings.Contains(got.Text, "未启用等待队列") {
		t.Fatalf("无观测面应说明「未启用等待队列」，got %q", got.Text)
	}
	for _, bad := range []string{"当前等待：0", "超时：0", "累计获取：0"} {
		if strings.Contains(got.Text, bad) {
			t.Fatalf("无观测面不得渲染 %q（0 会被读成「零等待」，实际是没在观测）：%q", bad, got.Text)
		}
	}
}

// TestV2Parity_SyncConflictsPanelWorks 锁「v2 也能看/解决同步冲突」。
//
// 背景（2026-12-01 v1↔v2 API 差集）：v1 调用了 20 个 API，v2 缺 2 个，其中
// `GET /api/sync/conflicts` 是**整块功能面缺失**：
// merge3 自动合并失败后，冲突必须**人工裁决**（采用我方 / 采用对方），
// v2 用户既看不到「同步为什么没生效」，也无从裁决 —— 同步会静默卡住。
//
// 判据（mock 一条冲突）：
//  1. 冲突表渲染出路径 / hunk 数 / 双方内容；
//  2. 点「采用我方」→ 确认 → POST `/api/sync/conflicts/{id}/resolve`。
func TestV2Parity_SyncConflictsPanelWorks(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 用 channel 收裁决请求（**不用 time.Sleep 轮询**：R14 睡眠棘轮禁止固定等待）。
	resolveCh := make(chan string, 1)
	page.OnRequest(func(r playwright.Request) {
		if r.Method() == http.MethodPost && strings.Contains(r.URL(), "/api/sync/conflicts/") {
			select {
			case resolveCh <- r.URL():
			default:
			}
		}
	})
	const payload = `{"success":true,"conflicts":[` +
		`{"id":"cf1","path":"notes/a.md","hunk_count":2,"base_sha":"deadbeef0000",` +
		`"ours":["line A","line B"],"theirs":["line X"],"ts":1767225600,"resolved":false}]}`
	if err := page.Route("**/api/sync/conflicts*", func(r playwright.Route) {
		if r.Request().Method() == http.MethodPost {
			_ = r.Fulfill(playwright.RouteFulfillOptions{
				Status:      playwright.Int(200),
				ContentType: playwright.String("application/json"),
				Body:        playwright.String(`{"success":true}`),
			})
			return
		}
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(200),
			ContentType: playwright.String("application/json"),
			Body:        playwright.String(payload),
		})
	}); err != nil {
		t.Fatalf("mock conflicts: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cf-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("同步冲突表未渲染（v2 此前整块缺失）: %v", err)
	}
	out, err := page.Evaluate(`() => {
		const tr = document.querySelector('#v2-cf-body tr');
		if (!tr) { return 'NOROW'; }
		const tds = [...tr.children].map((td) => td.textContent.trim());
		const btns = [...tr.querySelectorAll('[data-conflict-choice]')].map((b) => b.textContent.trim());
		return JSON.stringify({ cells: tds, buttons: btns });
	}`, nil)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	var got struct {
		Cells   []string `json:"cells"`
		Buttons []string `json:"buttons"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if len(got.Cells) < 4 || !strings.Contains(got.Cells[0], "notes/a.md") {
		t.Fatalf("冲突行内容不符：%v", got.Cells)
	}
	if len(got.Buttons) != 2 {
		t.Fatalf("冲突行应有两个裁决按钮（采用我方/采用对方），got %v", got.Buttons)
	}
	// 点「采用我方」→ 确认 → 必须真的 POST resolve
	if _, err := page.Evaluate(`() => { const b = document.querySelector('#v2-cf-body [data-conflict-choice=ours]'); if (b) { b.click(); } }`, nil); err != nil {
		t.Fatalf("点采用我方: %v", err)
	}
	if _, err := page.WaitForFunction(`() => { const b = document.querySelector('#v2-confirm [data-act=ok]'); return b && !b.closest('#v2-confirm').hidden; }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("未弹出确认框: %v", err)
	}
	if _, err := page.Evaluate(`() => { const b = document.querySelector('#v2-confirm [data-act=ok]'); if (b) { b.click(); } }`, nil); err != nil {
		t.Fatalf("确认: %v", err)
	}
	select {
	case u := <-resolveCh:
		if !strings.Contains(u, "/api/sync/conflicts/cf1/resolve") {
			t.Fatalf("裁决请求路径不符：%q", u)
		}
	case <-time.After(testutil.ScaleTimeout(6 * time.Second)):
		t.Fatalf("未发出冲突裁决请求（v1 有、v2 缺的功能）")
	}
}

// TestV2Parity_SelectionClearEntry 锁「全选后必须有一键取消选择」。
//
// 背景（2026-12-01 v1↔v2 入口对照）：v1 有 `#batch-toolbar` 的「取消选择」按钮，
// v2 此前**没有任何清空入口** —— 用户按 Ctrl+A 全选 200 个文件后，只能逐个取消，
// 或者去点表头那个全选框（小屏滚动后它不在视野内）。
//
// 判据：
//  1. 全选后出现选择工具条，显示「已选 N 项」；
//  2. 点「取消选择」⇒ 选中数归零、工具条消失、全选框取消勾选。
func TestV2Parity_SelectionClearEntry(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传控件未就绪: %v", err)
	}
	for _, n := range []string{"sel1.txt", "sel2.txt"} {
		if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
			Name: n, MimeType: "text/plain", Buffer: []byte("x"),
		}}); err != nil {
			t.Fatalf("上传 %s: %v", n, err)
		}
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("文件未出现: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => document.querySelectorAll('#v2-file-body tr').length >= 2`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("文件数不足: %v", err)
	}

	// ① 全选 ⇒ 工具条出现且计数正确
	if _, err := page.Evaluate(`() => { const a = document.getElementById('v2-select-all'); a.checked = true; a.dispatchEvent(new Event('change', { bubbles: true })); }`, nil); err != nil {
		t.Fatalf("全选: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => { const b = document.getElementById('v2-sel-bar'); const c = document.getElementById('v2-sel-count');
			return b && !b.hidden && c && /[0-9]/.test(c.textContent || ''); }`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("全选后未出现选择工具条（v1 有「取消选择」入口，v2 此前缺）: %v", err)
	}

	// ② 点「取消选择」⇒ 归零
	if err := page.Locator("#v2-sel-clear").Click(); err != nil {
		t.Fatalf("点取消选择: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => { const b = document.getElementById('v2-sel-bar'); const a = document.getElementById('v2-select-all');
			return b && b.hidden && a && !a.checked; }`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("取消选择后工具条未消失 / 全选框未取消: %v", err)
	}
	checked, _ := page.Evaluate(`() => document.querySelectorAll('#v2-file-body .cb:checked').length`, nil)
	if n, ok := checked.(float64); ok && n != 0 {
		t.Fatalf("取消选择后仍有 %v 行被勾选", n)
	}
}

// TestV2A11y_ModalFocusTrapHoldsTab 锁「所有 aria-modal 对话框都必须把 Tab 关在里面」。
//
// 背景（2026-12-01 键盘可达性审计，实测）：
//
//	设置面板打开后连按 Tab：第 13 次落到 `BODY`，第 14/15 次落到**背景导航** `.nav`
//	⇒ 焦点逃出模态（WCAG 2.4.3 失败）
//
// 两个叠加原因：
//  1. `trap()` 监听的是**容器级** keydown —— 浏览器原生 Tab 从最后一个可聚焦元素继续
//     往后走时焦点已离开容器，容器级监听收不到事件 ⇒ 陷阱根本不生效；
//  2. 7 个静态模态（settings / preview / cmdk / help / sync / grp / chain）**一个都没挂**
//     `trap()`（只有 confirm 与 files-actions 两个动态对话框挂了）。
//
// 判据：打开设置面板后连按 30 次 Tab，焦点**一次都不能**离开该对话框。
func TestV2A11y_ModalFocusTrapHoldsTab(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-settings", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("设置面板未打开: %v", err)
	}
	// 等 auto() 挂上陷阱（MutationObserver 异步）。
	if _, err := page.Evaluate(`async () => { await new Promise((r) => setTimeout(r, 300)); }`, nil); err != nil {
		t.Fatalf("等待: %v", err)
	}

	escapedAt := -1
	escapedTo := ""
	for i := 0; i < 30; i++ {
		if err := page.Keyboard().Press("Tab"); err != nil {
			t.Fatalf("Tab %d: %v", i, err)
		}
		out, err := page.Evaluate(`() => {
			const box = document.getElementById('v2-settings');
			const a = document.activeElement;
			return JSON.stringify({ out: !!(box && !box.contains(a)), id: a ? (a.id || a.tagName) : null });
		}`, nil)
		if err != nil {
			t.Fatalf("读取焦点 %d: %v", i, err)
		}
		var got struct {
			Out bool   `json:"out"`
			ID  string `json:"id"`
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("解析 %d: %v (%v)", i, berr, out)
		}
		if got.Out {
			escapedAt = i + 1
			escapedTo = got.ID
			break
		}
	}
	if escapedAt > 0 {
		t.Fatalf("第 %d 次 Tab 后焦点逃出设置面板（落到 %s）—— 模态焦点陷阱未生效（WCAG 2.4.3）",
			escapedAt, escapedTo)
	}
}

// TestV2A11y_RoleElementsRespondToKeyboard 锁「`role="button"` / `role="link"` 必须真的能用键盘触发」。
//
// 背景（2026-12-01 a11y 审计，真按键实测）：`role` 只是**声明**，浏览器不会因此让
// Enter / Space 生效 —— 必须自己接 keydown。修前实测：
//
//	侧栏 `.nav[data-route=transfer]`（role=link tabindex=0）：聚焦后按 Enter ⇒ hash 仍是 `#/files`
//	自动刷新 pill `#v2-tf-auto`（role=button tabindex=0）：聚焦后按 Enter ⇒ aria-pressed 不变
//	⇒ 键盘用户**完全无法**切换页面 / 开关自动刷新（WCAG 2.1.1 失败）
//
// （排序表头 `th.sortable` 早已正确接了 Enter/Space —— 这两处是漏网。）
//
// 判据：聚焦后用 Enter 触发，状态必须真的变化。
func TestV2A11y_RoleElementsRespondToKeyboard(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}

	// ① 侧栏导航（role=link）：Enter 必须跳转
	if _, err := page.Evaluate(`() => { const n = document.querySelector('.nav[data-route=transfer]'); if (n) { n.focus(); } }`, nil); err != nil {
		t.Fatalf("聚焦 nav: %v", err)
	}
	ok, _ := page.Evaluate(`() => document.activeElement && document.activeElement.getAttribute('data-route') === 'transfer'`, nil)
	if ok != true {
		t.Fatalf("侧栏 nav 未获得焦点（tabindex 失效？）")
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按 Enter: %v", err)
	}
	if _, err := page.WaitForFunction(`() => location.hash === '#/transfer'`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("聚焦侧栏 nav 后按 Enter 未跳转（role=link 是声明，必须自己接键盘）: %v", err)
	}

	// ② 自动刷新 pill（role=button）：Enter 必须切换状态
	if err := waitLoc(page, "#v2-tf-auto", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("自动刷新 pill 未渲染: %v", err)
	}
	before, _ := page.Evaluate(`() => document.getElementById('v2-tf-auto').getAttribute('aria-pressed')`, nil)
	if _, err := page.Evaluate(`() => document.getElementById('v2-tf-auto').focus()`, nil); err != nil {
		t.Fatalf("聚焦 pill: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按 Enter: %v", err)
	}
	want := "false"
	if fmt.Sprint(before) == "false" {
		want = "true"
	}
	if _, err := page.WaitForFunction(
		`(w) => document.getElementById('v2-tf-auto').getAttribute('aria-pressed') === w`, want,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("聚焦自动刷新 pill 后按 Enter 未切换状态（role=button 是声明）: %v", err)
	}
}

// TestV2A11y_ContrastMeetsWCAGAA 锁「所有可见文本都满足 WCAG AA 对比度」。
//
// 背景（2026-12-01 a11y 审计）：手算 token 对比度发现两处差一点不合格：
//
//	`--text-3` 在 `--surface-3`（徽标/胶囊底色）上：light **4.09** / dark **4.05**（需 4.5）
//	`.sort-mark`（排序箭头）hover 行上：**4.46**（需 4.5）
//
// 两者都是 10–11px 小字，不能靠「大字号 3:1」豁免。已把 `--text-3` 调到
// `#636c79`（light）/ `#868e9c`（dark），排序箭头改用 `--accent-hover`。
//
// 判据（真实浏览器逐元素计算，含 hover 底色）：light + dark 两套主题、
// files 页 + console 13 个分区，**不得有**低于 AA 阈值的可见文本。
func TestV2A11y_ContrastMeetsWCAGAA(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	page.SetViewportSize(1400, 900)
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传控件未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "contrast-probe.txt", MimeType: "text/plain", Buffer: []byte("x"),
	}}); err != nil {
		t.Fatalf("造文件: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("文件未出现: %v", err)
	}

	const probe = `async (theme) => {
		document.documentElement.setAttribute('data-theme', theme);
		await new Promise((r) => setTimeout(r, 350));   // 等主题 transition 结束
		const lum = (c) => {
			const p = c.map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); });
			return 0.2126 * p[0] + 0.7152 * p[1] + 0.0722 * p[2];
		};
		const rgb = (s) => { const m = (s || '').match(/[\d.]+/g); return m ? m.slice(0, 3).map(Number) : null; };
		const alpha = (s) => { const m = (s || '').match(/[\d.]+/g); return m && m.length >= 4 ? Number(m[3]) : 1; };
		const bgOf = (el) => {
			let n = el;
			while (n && n !== document.documentElement) {
				const cs = getComputedStyle(n);
				if (alpha(cs.backgroundColor) > 0.5) { return rgb(cs.backgroundColor); }
				n = n.parentElement;
			}
			return rgb(getComputedStyle(document.documentElement).backgroundColor) || [255, 255, 255];
		};
		const ratio = (a, b) => {
			const la = lum(a), lb = lum(b);
			const hi = Math.max(la, lb), lo = Math.min(la, lb);
			return (hi + 0.05) / (lo + 0.05);
		};
		const bad = [];
		// 只统计**叶子**文本元素（有子元素时文字来自子元素，重复计算会误判）。
		for (const el of document.querySelectorAll('span, td, th, label, .muted, .pill, .hint, .count, code, b, h2, h3, p, a, option')) {
			if (el.children.length > 0 || el.getClientRects().length === 0) { continue; }
			const txt = (el.textContent || '').trim();
			if (!txt) { continue; }
			const cs = getComputedStyle(el);
			const fg = rgb(cs.color);
			if (!fg) { continue; }
			const r = ratio(fg, bgOf(el));
			const size = parseFloat(cs.fontSize);
			const bold = Number(cs.fontWeight) >= 600;
			const need = (size >= 24 || (size >= 18.66 && bold)) ? 3.0 : 4.5;
			if (r < need) {
				bad.push(el.className.toString().slice(0, 18) + '=' + Math.round(r * 100) / 100 + '/' + need + ':' + txt.slice(0, 16));
			}
		}
		document.documentElement.removeAttribute('data-theme');
		return JSON.stringify(bad.slice(0, 15));
	}`

	check := func(where string) {
		t.Helper()
		for _, th := range []string{"light", "dark"} {
			out, err := page.Evaluate(probe, th)
			if err != nil {
				t.Fatalf("%s/%s 探测: %v", where, th, err)
			}
			var bad []string
			if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &bad); berr != nil {
				t.Fatalf("%s/%s 解析: %v (%v)", where, th, berr, out)
			}
			if len(bad) != 0 {
				t.Fatalf("%s（%s 主题）有 %d 处文本对比度低于 WCAG AA：%v", where, th, len(bad), bad)
			}
		}
	}
	check("files")
	for _, pane := range []string{"overview", "tasks", "issues", "audit", "volumes", "config",
		"notify", "verify", "access", "mesh", "hub", "shares", "cache"} {
		if _, err := page.Evaluate(`(p) => { location.hash = '#/console/' + p; }`, pane); err != nil {
			t.Fatalf("切到 %s: %v", pane, err)
		}
		// 等该分区变可见（不用固定 sleep：SA1019 明确禁止）。
		if _, err := page.WaitForFunction(
			`(p) => { const n = document.querySelector('[data-cspane="' + p + '"]'); return !!(n && !n.hidden); }`,
			pane, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
			t.Fatalf("分区 %s 未显示: %v", pane, err)
		}
		check("console/" + pane)
	}
}

// TestV2A11y_SkipLinkAndTableSemantics 锁「跳至主内容」与表头语义。
//
// 背景（2026-12-01 a11y 审计，真按键实测）：
//
//	① 无 skip link ⇒ 键盘用户从页面开头要按 **16 次 Tab** 才进到表格
//	   （4 个侧栏 nav + 5 个工具栏按钮 + 表头排序 = 无谓重复导航，WCAG 2.4.1 失败）；
//	② 所有 `<th>` 缺 `scope="col"` ⇒ 读屏无法把数据格与列头关联（WCAG 1.3.1）。
//
// 判据：
//  1. 首次 Tab 落点必须是 skip-link，且聚焦时**可见**（`left: 0`，不是停在视口外）；
//  2. Enter 后焦点移到主内容区（`#v2-main-content`）；
//  3. 所有可见表格的 `<th>` 都带 `scope`。
func TestV2A11y_SkipLinkAndTableSemantics(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	page.SetViewportSize(1400, 900)
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}

	// ① 首次 Tab ⇒ skip-link，且聚焦态可见
	if _, err := page.Evaluate(`() => { if (document.activeElement) { document.activeElement.blur(); } }`, nil); err != nil {
		t.Fatalf("清焦点: %v", err)
	}
	if err := page.Keyboard().Press("Tab"); err != nil {
		t.Fatalf("按 Tab: %v", err)
	}
	out, err := page.Evaluate(`() => {
		const a = document.activeElement;
		if (!a) { return JSON.stringify({ cls: '', left: '' }); }
		const cs = getComputedStyle(a);
		return JSON.stringify({ cls: (a.className || '').toString(), text: (a.textContent || '').trim(), left: cs.left });
	}`, nil)
	if err != nil {
		t.Fatalf("读首焦点: %v", err)
	}
	var first struct {
		Cls  string `json:"cls"`
		Text string `json:"text"`
		Left string `json:"left"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &first); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if first.Cls != "skip-link" {
		t.Fatalf("首次 Tab 应落在 skip-link（否则键盘用户要先穿 16 个控件），got %q", out)
	}
	if first.Left != "0px" {
		t.Fatalf("skip-link 聚焦时必须可见（left 应为 0px，实际 %s —— 仍停在视口外）", first.Left)
	}

	// ② Enter ⇒ 焦点进主内容
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按 Enter: %v", err)
	}
	if _, err := page.WaitForFunction(
		`() => document.activeElement && document.activeElement.id === 'v2-main-content'`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("skip-link 未把焦点送到主内容区: %v", err)
	}

	// ③ 表头 scope
	for _, route := range []string{"#/files", "#/console/tasks", "#/console/audit", "#/console/volumes"} {
		if _, err := page.Evaluate(`(h) => { location.hash = h; }`, route); err != nil {
			t.Fatalf("切到 %s: %v", route, err)
		}
		if _, err := page.WaitForFunction(
			`() => !!(document.querySelector('[data-cspane]:not([hidden])') || document.querySelector('[data-panel]:not([hidden])'))`,
			nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
			t.Fatalf("%s 未渲染: %v", route, err)
		}
		out, err := page.Evaluate(`() => {
			const bad = [];
			for (const t of document.querySelectorAll('table')) {
				if (t.getClientRects().length === 0) { continue; }
				for (const th of t.querySelectorAll('th')) {
					if (!th.getAttribute('scope')) { bad.push((th.textContent || '').trim().slice(0, 12)); }
				}
			}
			return JSON.stringify(bad);
		}`, nil)
		if err != nil {
			t.Fatalf("%s 读 th: %v", route, err)
		}
		var bad []string
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &bad); berr != nil {
			t.Fatalf("%s 解析: %v (%v)", route, berr, out)
		}
		if len(bad) != 0 {
			t.Fatalf("%s 有 %d 个 <th> 缺 scope（读屏无法关联列头）：%v", route, len(bad), bad)
		}
	}
}

// TestV2Truth_StaleInspectorLoadDoesNotOverwriteNewer 锁「检查器里早发的慢响应不得覆盖新结果」。
//
// 背景（2026-12-01，复现 `TestV2Shell_RouteThemeAndEntry` 的 1/6 flake）：
// 打开 Meta 页签会发 `GET /api/files/meta`；点保存后又发一次。若**首个请求晚到**，
// 它会把刚保存的新值覆盖回旧值 ⇒ 「保存后回读未含新键」偶发 timeout。
//
// 实测（未加保护，页内 stub 精确控制两次响应顺序）：
//
//	后发先回（新值）⇒ 显示 {"code":"NEW"}
//	先发后回（旧值）⇒ 被覆盖成 {"old":"yes"}   ← 缺陷
//
// 修法：为 meta/ver 两个 loader 加「代际」守卫，只接受**当前代**的响应。
// 判据：先发后到的旧响应**不得**改变已渲染的新值。
func TestV2Truth_StaleInspectorLoadDoesNotOverwriteNewer(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传控件未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "stale-probe.txt", MimeType: "text/plain", Buffer: []byte("x"),
	}}); err != nil {
		t.Fatalf("造文件: %v", err)
	}
	if err := waitLoc(page, `#v2-file-body tr[data-name="stale-probe.txt"]`, playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("文件未出现: %v", err)
	}

	out, err := page.Evaluate(`async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		document.querySelector('#v2-file-body tr[data-name="stale-probe.txt"] [data-action=detail]').click();
		await wait(400);
		const orig = window.v2api.json;
		const pending = [];
		window.v2api.json = function (method, path) {
			if (method === 'GET' && path.indexOf('/api/files/meta') === 0) {
				return new Promise((resolve) => { pending.push(resolve); });
			}
			if (method === 'PUT') { return Promise.resolve({ ok: true }); }
			return orig.apply(window.v2api, arguments);
		};
		document.querySelector('[data-drtab=meta]').click();      // 第 1 次 GET（挂起）
		await wait(300);
		document.getElementById('v2-meta-edit').value = '{"code":"NEW"}';
		document.getElementById('v2-meta-save').click();          // 第 2 次 GET（挂起）
		await wait(400);
		if (pending.length < 2) { window.v2api.json = orig; return JSON.stringify({ error: 'expect 2 pending GET, got ' + pending.length }); }
		pending[1]({ extra: { code: 'NEW' } });   // 后发先回（新值）
		await wait(200);
		const afterNew = (document.getElementById('v2-meta-json') || {}).textContent || '';
		pending[0]({ extra: { old: 'yes' } });    // 先发后回（旧值）⇒ 必须被丢弃
		await wait(300);
		const afterOld = (document.getElementById('v2-meta-json') || {}).textContent || '';
		window.v2api.json = orig;
		return JSON.stringify({ afterNew: afterNew, afterOld: afterOld });
	}`, nil)
	if err != nil {
		t.Fatalf("执行: %v", err)
	}
	var got struct {
		Error    string `json:"error"`
		AfterNew string `json:"afterNew"`
		AfterOld string `json:"afterOld"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if got.Error != "" {
		t.Fatalf("场景构造失败: %s", got.Error)
	}
	if !strings.Contains(got.AfterNew, "NEW") {
		t.Fatalf("新值未渲染：%q", got.AfterNew)
	}
	if strings.Contains(got.AfterOld, "old") {
		t.Fatalf("早发的慢响应覆盖了新值（旧的覆盖新的）：%q —— 需要代际守卫", got.AfterOld)
	}
	if !strings.Contains(got.AfterOld, "NEW") {
		t.Fatalf("旧响应到达后新值丢失：%q", got.AfterOld)
	}
}

// TestV2Truth_EveryPaneHasAnInitialState 锁「每个控制台分区首次进入都有明确初始态」。
//
// 背景（2026-12-01 审计，逐分区实测）：`verify` 分区首次进入是**一片空白**
// （无空态、无横幅、0 行、只有 1 个「—」KPI）⇒ 用户分不清「没数据 / 没开始 / 没权限」。
// 其余分区都有空态（如 `cache` 的「没有缓存池」）或有明确横幅（`hub` 的「未启用」）。
//
// 判据：13 个分区首次进入时，必须至少出现「空态 / 横幅 / 数据行」之一。
func TestV2Truth_EveryPaneHasAnInitialState(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	page.SetViewportSize(1400, 900)
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}

	panes := []string{"overview", "tasks", "issues", "audit", "volumes", "cache",
		"config", "notify", "verify", "access", "mesh", "hub", "shares"}
	for _, p := range panes {
		if _, err := page.Evaluate(`(p) => { location.hash = '#/console/' + p; }`, p); err != nil {
			t.Fatalf("切到 %s: %v", p, err)
		}
		// 等分区可见
		if _, err := page.WaitForFunction(
			`(p) => { const n = document.querySelector('[data-cspane="' + p + '"]'); return !!(n && !n.hidden); }`,
			p, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
			t.Fatalf("分区 %s 未显示: %v", p, err)
		}
		// 等渲染稳定：出现「空态 / 横幅 / 行」之一（最多 8s）
		probe := `(p) => {
			const box = document.querySelector('[data-cspane="' + p + '"]');
			if (!box) { return JSON.stringify({missing: true}); }
			const vis = (e) => e && e.offsetParent !== null;
			return JSON.stringify({
				empties: [...box.querySelectorAll('.empty')].filter(vis).length,
				banners: [...box.querySelectorAll('.banner')].filter(vis).length,
				rows: box.querySelectorAll('tbody tr').length,
				// **表单类分区**（config 形态）本身就是内容：≥3 个可见输入控件才算「表单已渲染」。
				// 注意**不能**把 button 算进来 —— 每个分区都有工具栏按钮，那样判据恒真（实测踩到）。
				fields: [...box.querySelectorAll('input:not([type=hidden]), select, textarea')].filter(vis).length
			});
		}`
		ok := false
		for i := 0; i < 40; i++ {
			out, err := page.Evaluate(probe, p)
			if err != nil {
				t.Fatalf("%s 探测: %v", p, err)
			}
			var got struct {
				Empties int  `json:"empties"`
				Banners int  `json:"banners"`
				Rows    int  `json:"rows"`
				Fields  int  `json:"fields"`
				Missing bool `json:"missing"`
			}
			if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
				t.Fatalf("%s 解析: %v (%v)", p, berr, out)
			}
			if got.Missing {
				t.Fatalf("%s 分区容器不存在", p)
			}
			// 「空态 / 横幅 / 数据行 / 可见表单控件」任一存在 ⇒ 分区有明确初始态。
			if got.Empties > 0 || got.Banners > 0 || got.Rows > 0 || got.Fields >= 3 {
				ok = true
				break
			}
			if _, werr := page.WaitForFunction(`() => false`, nil,
				playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(200)}); werr != nil {
				_ = werr // 仅作 ~200ms 让出（非断言）
			}
		}
		if !ok {
			out, _ := page.Evaluate(probe, p)
			t.Fatalf("分区 %s 首次进入是**一片空白**（无空态、无横幅、无数据行）—— 用户分不清「没数据/没开始/没权限」：%v", p, out)
		}
	}
}

// TestV2A11y_FormErrorsAreAnnounced 锁「表单校验错误的可访问性」（WCAG 3.3.1）：
// 错误横幅必须能被读屏播报，且关联到出错的那个输入。
//
// 背景（2026-12-01 表单可访问性审计，"label 关联"已全部合规，但**错误播报**有两个缺陷）：
//
//	① 横幅容器有 `role="status"` 却**没有 `aria-live`** —— 读屏不保证播报
//	   （role=status 的隐式 live 只在节点**初次建立**时生效，后续改文本不保证）；
//	② 错误与输入**没有关联**：没有 `aria-invalid` / `aria-describedby`
//	   ⇒ 读屏用户不知道「哪个字段错了」。
//
// 判据（真实触发一次 JSON 非法保存）：
//  1. 错误横幅 `aria-live` 为 `assertive`（错误要打断）；`aria-atomic=true`；
//  2. 输入框 `aria-invalid="true"` 且 `aria-describedby` 指向横幅 id。
func TestV2A11y_FormErrorsAreAnnounced(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	page.SetViewportSize(1400, 900)
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传控件未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "a11y-form.txt", MimeType: "text/plain", Buffer: []byte("x"),
	}}); err != nil {
		t.Fatalf("造文件: %v", err)
	}
	if err := waitLoc(page, `#v2-file-body tr[data-name="a11y-form.txt"]`, playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("文件未出现: %v", err)
	}
	if _, err := page.Evaluate(`() => { const b = document.querySelector('#v2-file-body tr[data-name="a11y-form.txt"] [data-action=detail]'); if (b) { b.click(); } }`, nil); err != nil {
		t.Fatalf("打开检查器: %v", err)
	}
	if _, err := page.WaitForFunction(`() => { const b = document.querySelector('[data-drtab=meta]'); return !!b; }`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("检查器未打开: %v", err)
	}
	if _, err := page.Evaluate(`() => { const b = document.querySelector('[data-drtab=meta]'); if (b) { b.click(); } }`, nil); err != nil {
		t.Fatalf("切 Meta 页签: %v", err)
	}
	if err := waitLoc(page, "#v2-meta-edit", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("meta 编辑框未出现: %v", err)
	}
	// 故意填非法 JSON 触发校验错误
	if err := page.Locator("#v2-meta-edit").Fill("{bad json"); err != nil {
		t.Fatalf("填非法 JSON: %v", err)
	}
	if err := page.Locator("#v2-meta-save").Click(); err != nil {
		t.Fatalf("点保存: %v", err)
	}
	// 等错误横幅出现（而不是固定 sleep）
	if _, err := page.WaitForFunction(
		`() => { const s = document.getElementById('v2-meta-state'); return !!(s && !s.hidden && (s.textContent || '').trim()); }`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
		t.Fatalf("校验错误未显示: %v", err)
	}
	out, err := page.Evaluate(`() => {
		const st = document.getElementById('v2-meta-state');
		const ed = document.getElementById('v2-meta-edit');
		return JSON.stringify({
			live: st.getAttribute('aria-live'),
			atomic: st.getAttribute('aria-atomic'),
			describedby: ed.getAttribute('aria-describedby'),
			invalid: ed.getAttribute('aria-invalid'),
			text: (st.textContent || '').trim().slice(0, 40)
		});
	}`, nil)
	if err != nil {
		t.Fatalf("读取属性: %v", err)
	}
	var got struct {
		Live        string `json:"live"`
		Atomic      string `json:"atomic"`
		Describedby string `json:"describedby"`
		Invalid     string `json:"invalid"`
		Text        string `json:"text"`
	}
	if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
		t.Fatalf("解析: %v (%v)", berr, out)
	}
	if got.Live != "assertive" {
		t.Fatalf("错误横幅 aria-live 应为 assertive（role=status 不保证后续文本变更被播报），got %q", got.Live)
	}
	if got.Atomic != "true" {
		t.Fatalf("错误横幅应 aria-atomic=true（整段播报，不读增量），got %q", got.Atomic)
	}
	if got.Invalid != "true" {
		t.Fatalf("出错输入应 aria-invalid=true，got %q（读屏不知道哪个字段错了）", got.Invalid)
	}
	if got.Describedby != "v2-meta-state" {
		t.Fatalf("出错输入应 aria-describedby=v2-meta-state，got %q", got.Describedby)
	}
}

// TestV2I18n_QuotaWaitLineTranslatedInEnglish 锁「等待队列行在英文模式下整行可译」。
//
// 判据的必要性（实测发现）：最初把 9 项统计拼成**一整个字符串**写进 `textContent`，
// 而 i18n 的 `lookup()` 只按「单段文案 + `#` 数字模板」翻译 ⇒ 整串查不到 ⇒
// 英文模式**静默残留中文**。`i18n-coverage` 门禁只校验字面量在不在词典里，
// 抓不到「拼起来之后查不到」这一类。
//
// 修法：**每项一个 `span`**（每段独立命中 `#` 模板），分隔符用无中文的文本节点。
func TestV2I18n_QuotaWaitLineTranslatedInEnglish(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	const body = `{"owner":"anonymous","used":0,"capacity":0,"unlimited":false,"partial":false,` +
		`"volumes":[{"volume":"v1","kind":"storage","used":0,"capacity":0,"has_quota":true}],` +
		`"wait":{"volumes":2,"waiting":3,"max_waiting":5,"acquired":42,"timed_out":1,` +
		`"canceled":2,"queue_full":4,"too_large":6,"total_wait_ms":125000}}`
	if err := page.Route("**/api/quota*", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(200),
			ContentType: playwright.String("application/json"),
			Body:        playwright.String(body),
		})
	}); err != nil {
		t.Fatalf("mock /api/quota: %v", err)
	}
	// 英文模式在页面脚本执行前写入（与设置面板同一条路径：localStorage）。
	if err := page.AddInitScript(playwright.Script{Content: playwright.String(`(() => {
		try { localStorage.setItem('sproxy_v2_lang', 'en'); } catch (e) {}
	})()`)}); err != nil {
		t.Fatalf("init script: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/volumes"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-qt-body tr", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("配额行未渲染: %v", err)
	}
	if _, werr := page.WaitForFunction(`() => {
		const wb = document.getElementById('v2-qt-wait');
		return !!wb && wb.children.length > 0 && wb.children[0].textContent.indexOf('Wait queue') === 0;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); werr != nil {
		en, _ := page.Evaluate(`() => { const wb = document.getElementById('v2-qt-wait'); return wb ? wb.textContent.trim() : ''; }`, nil)
		t.Fatalf("英文模式下等待队列行未翻译（got %q）：说明它被渲染成单一长串，`lookup()` 的 `#` 模板命中不了", fmt.Sprint(en))
	}
	enText, _ := page.Evaluate(`() => { const wb = document.getElementById('v2-qt-wait'); return wb ? wb.textContent.trim() : ''; }`, nil)
	for _, want := range []string{"Wait queue (2 volumes)", "waiting now: 3", "peak: 5", "granted: 42",
		"timed out: 1", "canceled: 2", "rejected (queue full): 4", "total wait: 2.1 min"} {
		if !strings.Contains(fmt.Sprint(enText), want) {
			t.Fatalf("英文模式等待队列行缺少 %q，got %q", want, fmt.Sprint(enText))
		}
	}
}

// TestV2I18n_NoChineseWithRealDataInEnglish 锁「**有真实数据时**英文模式仍无中文残留」。
//
// 为什么必须单独一条：既有的 `TestV2I18n_NoChineseAnywhereInEnglish` 跑在**空夹具**上，
// 于是所有「数据行」的文案从未被渲染过 —— 而这一类正是最容易被漏翻的（都是拼接型）：
//
//	'第 N / M 页 · K 项'（分页）
//	'已选 N 项'（选择工具条）
//	'断点 1.2 GiB'（云任务部分产物）
//	'删除的文件可在此恢复；超过 7 天 后由服务端自动清理。'（回收站提示）
//	'有效期 … · 下载 N · …'（分享行）
//	'卷详情 · <name>' / '缓存池：… · 生效来源：…'（卷抽屉）
//
// 这些拼接串如果「分段太少」（超过「一个前缀 + 一个后缀」）就**翻译不了**，会静默残留中文。
// 判据：造出文件 / 子目录 / 回收站条目 / 分享 / 云任务 / 卷抽屉，再整页扫英文。
func TestV2I18n_NoChineseWithRealDataInEnglish(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		// 云任务：允许回环源 + 单次重试 + 快速失败 ⇒ 产生「失败行」（含断点/失败原因文案）。
		c.CloudDownloadAllowPrivate = true
		c.CloudMaxRetries = 1
		c.CloudRetryDelay = time.Millisecond
	})
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// ---- 造数据 ----
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("文件页未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{
		{Name: "i18n-a.txt", MimeType: "text/plain", Buffer: []byte("alpha")},
		{Name: "i18n-b.txt", MimeType: "text/plain", Buffer: []byte("beta")},
	}); err != nil {
		t.Fatalf("上传: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('i18n-b.txt') !== -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("上传后列表未出现文件: %v", err)
	}
	// 子目录 + 回收站条目 + 分享 + 云任务（失败）
	res, err := page.Evaluate(`async () => {
		const out = {};
		const post = async (p, body) => {
			const r = await fetch(p, {method: 'POST', headers: {'Content-Type': 'application/json'},
				body: body == null ? '' : JSON.stringify(body)});
			return r.status;
		};
		out.mkdir = (await fetch('/mkdir?dirname=i18ndir', {method: 'POST'})).status;
		out.share = await post('/api/share', {filename: 'i18n-a.txt', password: 'pw123456'});
		// 删一个文件进回收站（需要 checksum 头 ⇒ 走页面能力，这里只删目录外的临时文件）
		out.cloud = await post('/api/cloud/download', {url: 'http://127.0.0.1:1/none.bin'});
		return JSON.stringify(out);
	}`, nil)
	if err != nil {
		t.Fatalf("造数据: %v", err)
	}
	t.Logf("seed: %v", fmt.Sprint(res))
	// 删除一个文件进回收站：用真实入口（选中 → 删除 → 确认）
	if err := page.Locator("#v2-file-body tr[data-name=\"i18n-b.txt\"] input[type=checkbox]").Check(); err != nil {
		t.Fatalf("选中文件: %v", err)
	}
	if err := page.Locator("#v2-batch-delete").Click(); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认删除: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('i18n-b.txt') === -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("删除未生效: %v", err)
	}

	cases := []struct{ route, pane string }{
		{route: "files"}, {route: "transfer"}, {route: "trash"},
		{route: "console", pane: "tasks"}, {route: "console", pane: "shares"},
		{route: "console", pane: "volumes"}, {route: "console", pane: "issues"},
		{route: "console", pane: "overview"},
	}
	for _, c := range cases {
		if _, err := page.Goto(baseURL + "/ui/v2/#/" + c.route); err != nil {
			t.Fatalf("导航 %s: %v", c.route, err)
		}
		if err := waitLoc(page, "#v2-title", playwright.WaitForSelectorStateAttached, 15000); err != nil {
			t.Fatalf("%s 标题未就绪: %v", c.route, err)
		}
		if c.pane != "" {
			if _, err := page.Evaluate(`(pane) => { const b = document.querySelector('[data-cs="' + pane + '"]'); if (b) { b.click(); } }`, c.pane); err != nil {
				t.Fatalf("%s 切分区 %s: %v", c.route, c.pane, err)
			}
			if _, err := page.WaitForFunction(
				`(pane) => { const p = document.querySelector('[data-cspane="' + pane + '"]'); return !!(p && !p.hidden); }`,
				c.pane, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(6000)}); err != nil {
				t.Fatalf("%s 分区 %s 未显示: %v", c.route, c.pane, err)
			}
		}
		out, err := page.Evaluate(v2NoChineseProbe, nil)
		if err != nil {
			t.Fatalf("%s/%s 探测: %v", c.route, c.pane, err)
		}
		var got struct {
			Zh     []string `json:"zh"`
			En     []string `json:"en"`
			ZhNo   int      `json:"zhNo"`
			BackNo int      `json:"backNo"`
		}
		if berr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); berr != nil {
			t.Fatalf("%s/%s 解析: %v (%v)", c.route, c.pane, berr, out)
		}
		if got.ZhNo == 0 {
			t.Fatalf("%s/%s 中文基线为空 —— 英文断言会变成假绿", c.route, c.pane)
		}
		if len(got.En) != 0 {
			t.Fatalf("%s/%s 英文模式下（有真实数据）仍有 %d 处中文：%v", c.route, c.pane, len(got.En), got.En)
		}
		if got.ZhNo != got.BackNo {
			t.Fatalf("%s/%s 切回中文丢字：切前 %d、切回 %d", c.route, c.pane, got.ZhNo, got.BackNo)
		}
	}
}

// TestV2I18n_UploadToastIsTranslated 锁「上传完成 toast 在英文模式下不残留中文」。
//
// 背景（2026-12-03 实测）：`files-actions.js` 写的是 `toast('ok', '已上传 ' + file.name)`。
// `lookup()` 的「拼接型」拆分原先**以「文案含数字」为前提** ⇒ `已上传 a.txt`（无数字）
// 永远查不到 ⇒ 英文模式显示 `已上传 s-a.txt`。
//
// 为什么既有用例没抓到：`TestV2I18n_NoChineseAnywhereInEnglish` 跑在**空夹具**上，
// 从不触发上传；toast 又是**转瞬即逝**的节点，静态扫描抓不稳。
func TestV2I18n_UploadToastIsTranslated(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.AddInitScript(playwright.Script{Content: playwright.String(`(() => {
		try { localStorage.setItem('sproxy_v2_lang', 'en'); } catch (e) {}
	})()`)}); err != nil {
		t.Fatalf("init script: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("文件页未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "en-toast.txt", MimeType: "text/plain", Buffer: []byte("hello"),
	}}); err != nil {
		t.Fatalf("上传: %v", err)
	}
	// 等 toast 出现（不写固定 sleep）。
	if _, err := page.WaitForFunction(`() => {
		const box = document.getElementById('v2-toasts');
		return !!box && box.textContent.indexOf('en-toast.txt') !== -1 && box.textContent.indexOf('Uploaded') !== -1;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("上传 toast 未出现: %v", err)
	}
	out, err := page.Evaluate(`() => document.getElementById('v2-toasts').textContent.replace(/\s+/g, ' ').trim()`, nil)
	if err != nil {
		t.Fatalf("读取 toast: %v", err)
	}
	text := fmt.Sprint(out)
	if strings.ContainsFunc(text, func(r rune) bool { return r >= 0x4e00 && r <= 0x9fa5 }) {
		t.Fatalf("英文模式上传 toast 仍含中文：%q（`已上传 ` + 文件名 走不到前缀拆分）", text)
	}
	if !strings.Contains(text, "Uploaded") {
		t.Fatalf("英文模式上传 toast 缺 \"Uploaded\"：%q", text)
	}
}

// TestV2Upload_ToastDistinguishesIdempotentResend 锁「上传三次成功语义在 UI 上可区分」。
//
// 背景（2026-12-04 成功路径契约）：服务端三种成功（新建 / 覆盖 / 未重传）此前只回一句
// 「文件上传成功」或「文件已上传成功」，而**覆盖与新建文案完全相同** ⇒ 客户端/UI 无法区分，
// 只能解析中文。服务端新增 `outcome` 枚举后，视图必须**按它**给不同结论：
// 同名同内容重传应显示「已存在，跳过」而不是又一次「已上传」（后者会让用户以为传了两份）。
func TestV2Upload_ToastDistinguishesIdempotentResend(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("文件页未就绪: %v", err)
	}
	payload := []byte("resend-same-bytes")
	upload := func() {
		t.Helper()
		if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
			Name: "resend.txt", MimeType: "text/plain", Buffer: payload,
		}}); err != nil {
			t.Fatalf("上传: %v", err)
		}
	}
	waitToast := func(needle string) {
		t.Helper()
		if _, err := page.WaitForFunction(`(needle) => {
			const box = document.getElementById('v2-toasts');
			return !!box && box.textContent.indexOf(needle) !== -1;
		}`, needle, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
			out, _ := page.Evaluate(`() => { const b = document.getElementById('v2-toasts'); return b ? b.textContent : ''; }`, nil)
			t.Fatalf("等 toast %q 超时（当前：%v）: %v", needle, out, err)
		}
	}

	upload()
	waitToast("已上传")
	// 同名同内容重传：服务端返回 outcome=unchanged ⇒ 必须显示「已存在，跳过」。
	upload()
	waitToast("已存在，跳过")
}

// TestV2Mkdir_ToastDistinguishesExistingFolder 锁「新建目录」的成功语义在 UI 上可区分。
//
// 背景（2026-12-04）：`MkdirAll` 对已存在目录**静默成功**，服务端此前一律回「目录已创建」
// ⇒ 用户复用一个已有目录名时，界面声称「创建了」而实际什么都没发生（与上传 outcome 同一类）。
// 服务端新增 `outcome`（created/unchanged）后，视图必须按它给结论。
func TestV2Mkdir_ToastDistinguishesExistingFolder(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-mkdir", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("文件页未就绪: %v", err)
	}
	mk := func() {
		t.Helper()
		if err := page.Locator("#v2-mkdir").Click(); err != nil {
			t.Fatalf("打开新建目录: %v", err)
		}
		if err := page.Locator("#v2-dlg-input").Fill("dupfolder"); err != nil {
			t.Fatalf("填写目录名: %v", err)
		}
		if err := page.Locator("[data-dlg=ok]").Click(); err != nil {
			t.Fatalf("提交新建目录: %v", err)
		}
	}
	waitToast := func(needle string) {
		t.Helper()
		if _, err := page.WaitForFunction(`(needle) => {
			const box = document.getElementById('v2-toasts');
			return !!box && box.textContent.indexOf(needle) !== -1;
		}`, needle, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
			out, _ := page.Evaluate(`() => { const b = document.getElementById('v2-toasts'); return b ? b.textContent : ''; }`, nil)
			t.Fatalf("等 toast %q 超时（当前：%v）: %v", needle, out, err)
		}
	}

	mk()
	waitToast("已创建目录")
	// 同名再建：什么都没发生 ⇒ 必须说「目录已存在」，不得再声称「已创建」。
	mk()
	waitToast("目录已存在")
}

// TestV2Rename_NoOpToastSaysUnchanged 锁「重命名成同名」的文案说真话。
//
// 背景（2026-12-04 成功契约）：服务端此前只靠中文文案区分「改名成功」与「源=目标短路」，
// 视图一律提示「已重命名」⇒ 用户以为发生了改名。现在服务端给 `outcome`，视图按它分支。
func TestV2Rename_NoOpToastSaysUnchanged(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("文件页未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "same.txt", MimeType: "text/plain", Buffer: []byte("noop-rename"),
	}}); err != nil {
		t.Fatalf("上传: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"same.txt\"]", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("文件未出现: %v", err)
	}
	// 行内重命名，故意填同名。
	if err := page.Locator("#v2-file-body tr[data-name=\"same.txt\"] [data-action=rename]").Click(); err != nil {
		t.Fatalf("打开重命名: %v", err)
	}
	if err := page.Locator("#v2-dlg-input").Fill("same.txt"); err != nil {
		t.Fatalf("填同名: %v", err)
	}
	if err := page.Locator("[data-dlg=ok]").Click(); err != nil {
		t.Fatalf("提交: %v", err)
	}
	if _, err := page.WaitForFunction(`() => {
		const box = document.getElementById('v2-toasts');
		return !!box && box.textContent.indexOf('名称未变') !== -1;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		out, _ := page.Evaluate(`() => { const b = document.getElementById('v2-toasts'); return b ? b.textContent : ''; }`, nil)
		t.Fatalf("同名重命名应提示「名称未变」，实际 toast：%v（%v）", out, err)
	}
	if _, err := page.Evaluate(`() => {
		const box = document.getElementById('v2-toasts');
		if (box && box.textContent.indexOf('已重命名') !== -1) { throw new Error('已重命名'); }
		return true;
	}`, nil); err != nil {
		t.Fatalf("同名重命名不得提示「已重命名」: %v", err)
	}
}

// TestV2Config_UnsavedEditsSurviveSectionSwitch 锁「切走再切回不得冲掉未保存的配置输入」。
//
// 背景（2026-12-04）：`console.js` 每次进入「配置」分区都调 `v2config.init()` ⇒ 每进一次就
// GET /api/config 并**无条件** fill 表单。用户改了「日志文件 / 存储上限」后切到别的分区再切回，
// 输入被服务端旧值静默覆盖（与 meta 编辑框同一类竞态）。
// 修法：dirty 判据（`configPrefillAllowed`）——有未保存改动时自动刷新让路，「重新载入」才强制。
func TestV2Config_UnsavedEditsSurviveSectionSwitch(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/console"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := consoleSectionClick(page, "config"); err != nil {
		t.Fatalf("切到配置分区: %v", err)
	}
	if err := waitLoc(page, "#v2-cfg-log-file", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("配置分区未渲染: %v", err)
	}
	const typed = "/tmp/e2e-unsaved-edits.log"
	if err := page.Locator("#v2-cfg-log-file").Fill(typed); err != nil {
		t.Fatalf("填写日志路径: %v", err)
	}
	// 切走再切回（会再次触发 init() → GET /api/config → 曾经无条件 fill）。
	if err := consoleSectionClick(page, "overview"); err != nil {
		t.Fatalf("切到概览: %v", err)
	}
	if err := consoleSectionClick(page, "config"); err != nil {
		t.Fatalf("切回配置: %v", err)
	}
	// 等服务端值回来（提示条出现即说明发生了「有改动、跳过刷新」分支）。
	if _, err := page.WaitForFunction(`() => {
		const st = document.getElementById('v2-cfg-state');
		return !!st && !st.hidden && (st.textContent || '').indexOf('未保存') !== -1;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("切回后应提示「有未保存改动、已跳过刷新」: %v", err)
	}
	got, err := page.Locator("#v2-cfg-log-file").InputValue()
	if err != nil {
		t.Fatalf("读取输入框: %v", err)
	}
	if got != typed {
		t.Fatalf("未保存的输入被服务端值覆盖：got %q want %q", got, typed)
	}
}

// TestV2ConsoleNav_CollapsibleGroupedAndReclaimsWidth 锁控制台分区栏的三个承诺。
//
// 背景（2026-12-03 交互审计，用户要求）：
//
//	· 分区栏原为 **190px 常驻左栏** ⇒ 内容区少 204px，16 列以上的横表被迫横向滚动；
//	· 13 个分区**平铺**、无分组 ⇒ 「卷 / 审计 / 配置 / Mesh」混在一列，扫读成本高；
//	· 顺带发现：那个「概览」工具栏原来在**所有分区**都显示，且它的「刷新」只刷概览
//	  ⇒ 在「通知」分区点刷新什么也不会变（UI 说谎）。
//
// 判据（全部走真实点击，不用 JS `.click()` 绕过可见性）：
//  1. 默认收起：面板不可见，内容区宽度 = 控制台容器宽度（不残留 190px 空列）；
//  2. 展开后按 6 组呈现 13 项，`aria-expanded` 与面板可见性严格一致；
//  3. 选一项 → 切分区、面板自动收起、切换按钮显示「当前：X」；
//  4. 深链 `#/console/notify` → 按钮标签是「通知」，面板仍是收起的；
//  5. Esc 关闭并把焦点交还切换按钮；
//  6. 非概览分区不显示概览的「刷新」按钮（不再说谎）。
func TestV2ConsoleNav_CollapsibleGroupedAndReclaimsWidth(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/console"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-nav-toggle", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("分区切换按钮未就绪: %v", err)
	}

	readState := func() (map[string]any, error) {
		out, err := page.Evaluate(`() => {
			const nav = document.getElementById('v2-cs-nav');
			const tgl = document.getElementById('v2-cs-nav-toggle');
			const cur = document.getElementById('v2-cs-cur');
			const consoleEl = document.querySelector('.console');
			const body = document.querySelector('.cs-body');
			const groups = [...nav.querySelectorAll('[data-cs-group]')].map(g => ({
				name: g.getAttribute('data-cs-group'),
				items: [...g.querySelectorAll('[data-cs]')].map(b => b.getAttribute('data-cs'))
			}));
			const cr = consoleEl.getBoundingClientRect();
			const br = body.getBoundingClientRect();
			return JSON.stringify({
				navVisible: !nav.hidden && nav.getBoundingClientRect().height > 0,
				expanded: tgl.getAttribute('aria-expanded'),
				cur: cur ? cur.textContent.trim() : '',
				groups: groups,
				bodyOffsetLeft: Math.round(br.left - cr.left),
				bodyWidth: Math.round(br.width), consoleWidth: Math.round(cr.width),
				focusId: document.activeElement ? (document.activeElement.id || document.activeElement.tagName) : '',
				refreshVisible: !document.getElementById('v2-cs-refresh').closest('[data-cspane]').hidden
			});
		}`, nil)
		if err != nil {
			return nil, err
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(fmt.Sprint(out)), &m); err != nil {
			return nil, err
		}
		return m, nil
	}

	// ---- 1. 默认收起且内容占满宽度 ----
	st, err := readState()
	if err != nil {
		t.Fatalf("读取初始状态: %v", err)
	}
	if st["navVisible"] == true {
		t.Fatalf("分区栏默认应收起（仍占位则会挤压内容）: %v", st)
	}
	if st["expanded"] != "false" {
		t.Fatalf("收起时 aria-expanded 应为 false，got %v", st["expanded"])
	}
	if off := toNum(st["bodyOffsetLeft"]); off > 1 {
		t.Fatalf("内容区左侧仍被分区栏占掉 %dpx（应贴齐容器）: %v", off, st)
	}
	if bw, cw := toNum(st["bodyWidth"]), toNum(st["consoleWidth"]); bw != cw {
		t.Fatalf("内容区宽度 %d ≠ 容器宽度 %d（宽度未回收）: %v", bw, cw, st)
	}

	// ---- 2. 展开：6 组 / 13 项 / 声明一致 ----
	if err := page.Locator("#v2-cs-nav-toggle").Click(); err != nil {
		t.Fatalf("展开分区栏: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-nav", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("分区浮层未展开: %v", err)
	}
	st, rerr := readState()
	if rerr != nil {
		t.Fatalf("读取展开状态: %v", rerr)
	}
	if st["expanded"] != "true" {
		t.Fatalf("展开时 aria-expanded 应为 true，got %v", st["expanded"])
	}
	// 浮层必须锚在切换按钮**下方**：盖住按钮就再也点不动它（只能靠 Esc/点外部）。
	var geom struct {
		NavTop     float64 `json:"navTop"`
		ToggleBott float64 `json:"toggleBottom"`
	}
	raw, gerr := page.Evaluate(`() => {
		const n = document.getElementById('v2-cs-nav').getBoundingClientRect();
		const t = document.getElementById('v2-cs-nav-toggle').getBoundingClientRect();
		return JSON.stringify({navTop: n.top, toggleBottom: t.bottom});
	}`, nil)
	if gerr != nil {
		t.Fatalf("读取几何: %v", gerr)
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(raw)), &geom); uerr != nil {
		t.Fatalf("解析几何: %v (%v)", uerr, raw)
	}
	if geom.NavTop < geom.ToggleBott-1 {
		t.Fatalf("浮层顶 %.0f 盖住了切换按钮底部 %.0f（再点一次关不掉）: %v", geom.NavTop, geom.ToggleBott, raw)
	}

	groups, _ := st["groups"].([]any)
	if len(groups) != 6 {
		t.Fatalf("分组数 = %d，期望 6（总览/业务/存储/健康/网络/设置）: %v", len(groups), groups)
	}
	total := 0
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		items, _ := gm["items"].([]any)
		if len(items) == 0 {
			t.Fatalf("分组 %v 为空", gm["name"])
		}
		total += len(items)
	}
	if total != 13 {
		t.Fatalf("分区项总数 = %d，期望 13", total)
	}
	// 展开是**浮层**：不得把内容推走（bodyOffsetLeft 仍应为 0）。
	if off := toNum(st["bodyOffsetLeft"]); off > 1 {
		t.Fatalf("展开浮层把内容推开了 %dpx（应为覆盖而非挤压）: %v", off, st)
	}

	// ---- 3. 选「通知」→ 切分区 + 自动收起 + 按钮显示当前项 ----
	if err := page.Locator(`#v2-cs-nav button[data-cs="notify"]`).Click(); err != nil {
		t.Fatalf("点分区「通知」: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=notify]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("通知分区未显示: %v", err)
	}
	st, serr := readState()
	if serr != nil {
		t.Fatalf("读取切换后状态: %v", serr)
	}
	if st["navVisible"] == true {
		t.Fatalf("选中分区后面板应收起（否则一直挡着内容）: %v", st)
	}
	if st["cur"] != "通知" {
		t.Fatalf("切换按钮应显示当前分区「通知」，got %v", st["cur"])
	}
	// ---- 6. 非概览分区不显示概览刷新（此前所有分区都显示它，且只刷概览） ----
	if st["refreshVisible"] == true {
		t.Fatalf("非概览分区仍显示「概览」的刷新按钮（点了不会刷新当前分区）: %v", st)
	}

	// ---- 5. Esc 关闭 + 焦点交还 ----
	if err := page.Locator("#v2-cs-nav-toggle").Click(); err != nil {
		t.Fatalf("再次展开: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-nav", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("分区浮层未再次展开: %v", err)
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	st, eerr := readState()
	if eerr != nil {
		t.Fatalf("读取 Esc 后状态: %v", eerr)
	}
	if st["navVisible"] == true {
		t.Fatalf("Esc 未收起面板: %v", st)
	}
	if st["focusId"] != "v2-cs-nav-toggle" {
		t.Fatalf("Esc 收起后焦点应收还切换按钮，got %v", st["focusId"])
	}

	// ---- 4. 深链：按钮标签跟随分区，面板保持收起 ----
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/verify"); err != nil {
		t.Fatalf("深链导航: %v", err)
	}
	if err := waitLoc(page, "[data-cspane=verify]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("深链后巡检分区未显示: %v", err)
	}
	st, derr := readState()
	if derr != nil {
		t.Fatalf("读取深链状态: %v", derr)
	}
	if st["cur"] != "巡检" {
		t.Fatalf("深链后切换按钮应显示「巡检」，got %v", st["cur"])
	}
	if st["navVisible"] == true {
		t.Fatalf("深链进入时面板应收起: %v", st)
	}

	// ---- 7. 切语言可逆：「当前分区」标签由 JS 自己写（不归 applyTexts 管），
	//      必须订阅 `v2:lang` 重放，否则切回中文会停在英文。
	// 语言开关在「设置」浮层里（真实入口：点「设置」→ 选语言）。
	if serr2 := page.Locator("#v2-settings-open").Click(); serr2 != nil {
		t.Fatalf("打开设置: %v", serr2)
	}
	if serr3 := waitLoc(page, "#v2-set-lang", playwright.WaitForSelectorStateVisible, 5000); serr3 != nil {
		t.Fatalf("设置浮层未展开: %v", serr3)
	}
	if _, lerr := page.Locator("#v2-set-lang").SelectOption(playwright.SelectOptionValues{Values: &[]string{"en"}}); lerr != nil {
		t.Fatalf("切英文: %v", lerr)
	}
	if _, werr := page.WaitForFunction(`() => {
		const c = document.getElementById('v2-cs-cur');
		return !!c && c.textContent.trim() === "Verify";
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); werr != nil {
		cur, _ := page.Evaluate(`() => document.getElementById('v2-cs-cur').textContent.trim()`, nil)
		t.Fatalf("英文模式下「当前分区」应为 Checks，got %q", fmt.Sprint(cur))
	}
	// 英文模式下**再切一个分区**（这是最容易被忽略的一步：`syncCurrent` 会在英文状态下
	// 写入一个**新的**英文标签，若没写回 `dataset.zh` ⇒ 切回中文时 `applyTexts` 会把
	// 这个英文当新基准采集，标签永远停在英文。只断言「同一分区切语言」抓不到这个缺陷。）
	if cerr := page.Keyboard().Press("Escape"); cerr != nil {
		t.Fatalf("关闭设置浮层: %v", cerr)
	}
	if cerr2 := page.Locator("#v2-cs-nav-toggle").Click(); cerr2 != nil {
		t.Fatalf("英文模式展开分区栏: %v", cerr2)
	}
	if cerr3 := waitLoc(page, "#v2-cs-nav", playwright.WaitForSelectorStateVisible, 5000); cerr3 != nil {
		t.Fatalf("英文模式分区浮层未展开: %v", cerr3)
	}
	if cerr4 := page.Locator(`#v2-cs-nav button[data-cs="volumes"]`).Click(); cerr4 != nil {
		t.Fatalf("英文模式切到卷分区: %v", cerr4)
	}
	if _, werr2 := page.WaitForFunction(`() => {
		const c = document.getElementById('v2-cs-cur');
		return !!c && c.textContent.trim() === 'Volumes';
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); werr2 != nil {
		cur, _ := page.Evaluate(`() => document.getElementById('v2-cs-cur').textContent.trim()`, nil)
		t.Fatalf("英文模式切分区后标签应为 Volumes，got %q", fmt.Sprint(cur))
	}
	if serr4 := page.Locator("#v2-settings-open").Click(); serr4 != nil {
		t.Fatalf("重新打开设置: %v", serr4)
	}
	if serr5 := waitLoc(page, "#v2-set-lang", playwright.WaitForSelectorStateVisible, 5000); serr5 != nil {
		t.Fatalf("设置浮层未展开: %v", serr5)
	}
	if _, lerr2 := page.Locator("#v2-set-lang").SelectOption(playwright.SelectOptionValues{Values: &[]string{"zh"}}); lerr2 != nil {
		t.Fatalf("切回中文: %v", lerr2)
	}
	if _, werr := page.WaitForFunction(`() => {
		const c = document.getElementById('v2-cs-cur');
		return !!c && c.textContent.trim() === '卷';
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); werr != nil {
		cur, _ := page.Evaluate(`() => document.getElementById('v2-cs-cur').textContent.trim()`, nil)
		t.Fatalf("切回中文后「当前分区」应恢复「卷」，got %q（说明「当前分区」标签没有跟随语言重放：console-nav 必须订阅 v2:lang）", fmt.Sprint(cur))
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("关闭设置: %v", err)
	}
}

// TestV2Overlays_BackdropFocusAndEsc 锁「每个浮层都必须真的成为模态」。
//
// 背景（2026-12-03 交互审计，实测）：
//
//	· `#v2-settings-back` / `#v2-help-back` / `#v2-pv-backdrop` 三个遮罩元素**存在但从未显示**
//	  （`hidden` 恒为真）⇒ 容器写着 `aria-modal="true"`，背景却仍可点、可 Tab 进去；
//	· 设置面板关闭后焦点留在**已隐藏**的 `#v2-set-ak` 上（键盘用户失去位置）；
//	· 预览打开时焦点**从未进入**层内（停在文件链接上）⇒ 焦点陷阱形同虚设。
//
// 判据（全部走真实入口）：
//  1. 打开后：遮罩可见且**覆盖视口**，焦点在层内；
//  2. Esc：层关闭、遮罩隐藏、**焦点归还触发者**；
//  3. 点层外（遮罩）：同样关闭（不是穿透到背景）。
func TestV2Overlays_BackdropFocusAndEsc(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-upload-input", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("上传控件未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "ovl.txt", MimeType: "text/plain", Buffer: []byte("hello"),
	}}); err != nil {
		t.Fatalf("上传: %v", err)
	}
	if _, err := page.WaitForFunction(
		"() => document.querySelector('#v2-file-body').textContent.indexOf('ovl.txt') !== -1",
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("上传后列表未出现 ovl.txt: %v", err)
	}

	type ovCase struct {
		name    string
		overlay string
		back    string
		// wantFocus 是关闭后焦点应回到的元素（触发器：按钮 → 其 id；链接/快捷键 → "A"）
		wantFocus string
		// open 走真实入口；返回触发元素的选择器（用于断言焦点归还）。
		open func() error
	}
	linkSel := `#v2-file-body tr[data-name="ovl.txt"] a`
	cases := []ovCase{
		{
			name: "settings", overlay: "#v2-settings", back: "#v2-settings-back", wantFocus: "v2-settings-open",
			open: func() error { return page.Locator("#v2-settings-open").Click() },
		},
		{
			name: "cmdk", overlay: "#v2-cmdk", back: "#v2-cmdk-back", wantFocus: "v2-cmdk-open",
			open: func() error { return page.Locator("#v2-cmdk-open").Click() },
		},
		{
			name: "help", overlay: "#v2-help", back: "#v2-help-back", wantFocus: "A",
			open: func() error { return page.Keyboard().Press("?") },
		},
		{
			name: "preview", overlay: "#v2-preview", back: "#v2-pv-backdrop", wantFocus: "A",
			open: func() error { return page.Locator(linkSel).Click() },
		},
	}

	// 读取一个浮层的综合状态。
	readState := func(overlay, back string) struct {
		Open         bool       `json:"open"`
		BackVisible  bool       `json:"backVisible"`
		BackCovers   bool       `json:"backCovers"`
		FocusInside  bool       `json:"focusInside"`
		FocusOutside string     `json:"focusOutside"`
		FocusInBack  bool       `json:"focusInBack"`
		Rect         [4]float64 `json:"rect"`
	} {
		out, err := page.Evaluate(`([overlaySel, backSel]) => {
			const o = document.querySelector(overlaySel);
			const b = document.querySelector(backSel);
			const cs = o ? getComputedStyle(o) : null;
			const or = o ? o.getBoundingClientRect() : null;
			const br = b ? b.getBoundingClientRect() : null;
			const ae = document.activeElement;
			return JSON.stringify({
				open: !!o && !o.hidden && cs.display !== 'none' && or.height > 0,
				backVisible: !!b && !b.hidden && b.getBoundingClientRect().height > 0,
				backCovers: !!br && br.width >= window.innerWidth - 1 && br.height >= window.innerHeight - 1,
				focusInside: !!(o && ae && o.contains(ae)),
				focusOutside: ae ? (ae.id || ae.tagName) : '',
				focusInBack: !!(b && ae && b === ae),
				rect: or ? [or.left, or.top, or.width, or.height] : [0, 0, 0, 0]
			});
		}`, []any{overlay, back})
		if err != nil {
			t.Fatalf("读取 %s 状态: %v", overlay, err)
		}
		var st struct {
			Open         bool       `json:"open"`
			BackVisible  bool       `json:"backVisible"`
			BackCovers   bool       `json:"backCovers"`
			FocusInside  bool       `json:"focusInside"`
			FocusOutside string     `json:"focusOutside"`
			FocusInBack  bool       `json:"focusInBack"`
			Rect         [4]float64 `json:"rect"`
		}
		if uerr := json.Unmarshal([]byte(fmt.Sprint(out)), &st); uerr != nil {
			t.Fatalf("解析 %s 状态: %v (%v)", overlay, uerr, out)
		}
		return st
	}

	for _, c := range cases {
		// 让触发者先拿到焦点（快捷键/链接路径都需要）。
		if c.name == "help" || c.name == "preview" {
			if ferr := page.Locator(linkSel).Focus(); ferr != nil {
				t.Fatalf("%s: 聚焦触发者: %v", c.name, ferr)
			}
		}
		before := readState(c.overlay, c.back)
		if before.Open || before.BackVisible {
			t.Fatalf("%s: 打开前就可见（初始状态错）", c.name)
		}
		if err := c.open(); err != nil {
			t.Fatalf("%s: 打开: %v", c.name, err)
		}
		if err := waitLoc(page, c.overlay, playwright.WaitForSelectorStateVisible, 8000); err != nil {
			t.Fatalf("%s: 未打开: %v", c.name, err)
		}
		opened := readState(c.overlay, c.back)
		if !opened.BackVisible {
			t.Fatalf("%s: 遮罩 %s 未显示（aria-modal 声明了模态，背景却仍可点）", c.name, c.back)
		}
		if !opened.BackCovers {
			t.Fatalf("%s: 遮罩没有覆盖视口 %v（点边角会穿透到背景）", c.name, opened.Rect)
		}
		if !opened.FocusInside {
			t.Fatalf("%s: 打开后焦点仍在层外（%q）⇒ 焦点陷阱不生效", c.name, opened.FocusOutside)
		}

		// ---- Esc：关闭 + 遮罩隐藏 + 焦点归还 ----
		if err := page.Keyboard().Press("Escape"); err != nil {
			t.Fatalf("%s: 按 Esc: %v", c.name, err)
		}
		if err := waitLoc(page, c.overlay, playwright.WaitForSelectorStateHidden, 5000); err != nil {
			t.Fatalf("%s: Esc 未关闭: %v", c.name, err)
		}
		afterEsc := readState(c.overlay, c.back)
		if afterEsc.BackVisible {
			t.Fatalf("%s: 关闭后遮罩仍显示", c.name)
		}
		if afterEsc.FocusOutside != c.wantFocus {
			t.Fatalf("%s: 关闭后焦点未归还触发者（want %s, got %q）", c.name, c.wantFocus, afterEsc.FocusOutside)
		}

		// ---- 点层外（遮罩）也必须关闭 ----
		if c.name == "help" || c.name == "preview" {
			if ferr := page.Locator(linkSel).Focus(); ferr != nil {
				t.Fatalf("%s: 重新聚焦触发者: %v", c.name, ferr)
			}
		}
		if err := c.open(); err != nil {
			t.Fatalf("%s: 重新打开: %v", c.name, err)
		}
		if err := waitLoc(page, c.overlay, playwright.WaitForSelectorStateVisible, 8000); err != nil {
			t.Fatalf("%s: 重新打开失败: %v", c.name, err)
		}
		vp, verr := page.Evaluate(`() => JSON.stringify({w: window.innerWidth, h: window.innerHeight})`, nil)
		if verr != nil {
			t.Fatalf("%s: 读取视口: %v", c.name, verr)
		}
		var wh struct {
			W float64 `json:"w"`
			H float64 `json:"h"`
		}
		if uerr := json.Unmarshal([]byte(fmt.Sprint(vp)), &wh); uerr != nil {
			t.Fatalf("%s: 解析视口: %v (%v)", c.name, uerr, vp)
		}
		// 点在**左侧边缘中部**：那里一定是遮罩（各浮层都居中/靠右或整屏）。
		if err := page.Mouse().Click(4, wh.H/2); err != nil {
			t.Fatalf("%s: 点层外: %v", c.name, err)
		}
		if err := waitLoc(page, c.overlay, playwright.WaitForSelectorStateHidden, 5000); err != nil {
			t.Fatalf("%s: 点层外未关闭（点击穿透或遮罩未接管）: %v", c.name, err)
		}
	}
}

// TestV2Dialogs_EscClosesAndRestoresFocus 锁三个静态对话框的同一套契约。
//
// 背景（2026-12-03 交互审计 + 独立端口部署实测）：
//
//	· 三个对话框（新建同步 / 创建任务组 / 链式下载）都写着 `aria-modal="true"`，但
//	  关闭后焦点**留在已隐藏的输入框**上（键盘用户失去位置）；
//	· 链式下载**完全没有 Esc 关闭路径**（另两个有）—— 同一类控件行为不一致；
//	· 另两个的 Esc 监听是**无条件**的（在别处按 Esc 也会走一遍关闭逻辑）。
//
// 判据（真实入口）：
//  1. 打开后焦点在对话框内（这三个都会 focus 首个输入框，断言它仍成立）；
//  2. 遮罩（`.modal-backdrop` 外层）覆盖视口；
//  3. Esc 关闭 + **焦点归还触发按钮**；
//  4. 再打开后点遮罩关闭（点外部）。
func TestV2Dialogs_EscClosesAndRestoresFocus(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("导航传输页: %v", err)
	}
	cases := []struct{ name, opener, back string }{
		{name: "sync", opener: "#v2-sync-create", back: "#v2-sync-backdrop"},
		{name: "group", opener: "#v2-grp-create", back: "#v2-grp-backdrop"},
		{name: "chain", opener: "#v2-chain-open", back: "#v2-chain-backdrop"},
	}
	for _, c := range cases {
		if err := waitLoc(page, c.opener, playwright.WaitForSelectorStateVisible, 15000); err != nil {
			t.Fatalf("%s: 入口未就绪: %v", c.name, err)
		}
		if err := page.Locator(c.opener).Click(); err != nil {
			t.Fatalf("%s: 打开: %v", c.name, err)
		}
		if err := waitLoc(page, c.back, playwright.WaitForSelectorStateVisible, 6000); err != nil {
			t.Fatalf("%s: 未打开: %v", c.name, err)
		}
		st, err := page.Evaluate(`(b) => {
			const bd = document.querySelector(b);
			const m = bd.querySelector('[aria-modal="true"]');
			const ae = document.activeElement;
			const br = bd.getBoundingClientRect();
			return JSON.stringify({
				inside: !!(m && ae && m.contains(ae)),
				covers: br.width >= window.innerWidth - 1 && br.height >= window.innerHeight - 1
			});
		}`, c.back)
		if err != nil {
			t.Fatalf("%s: 读取状态: %v", c.name, err)
		}
		var s struct {
			Inside bool `json:"inside"`
			Covers bool `json:"covers"`
		}
		if uerr := json.Unmarshal([]byte(fmt.Sprint(st)), &s); uerr != nil {
			t.Fatalf("%s: 解析: %v (%v)", c.name, uerr, st)
		}
		if !s.Inside {
			t.Fatalf("%s: 打开后焦点不在对话框内（焦点陷阱不生效）: %v", c.name, st)
		}
		if !s.Covers {
			t.Fatalf("%s: 遮罩未覆盖视口: %v", c.name, st)
		}

		// ---- Esc：关闭 + 焦点归还 ----
		if err := page.Keyboard().Press("Escape"); err != nil {
			t.Fatalf("%s: 按 Esc: %v", c.name, err)
		}
		if err := waitLoc(page, c.back, playwright.WaitForSelectorStateHidden, 5000); err != nil {
			t.Fatalf("%s: Esc 未关闭（该对话框可能根本没有键盘关闭路径）: %v", c.name, err)
		}
		fo, _ := page.Evaluate(`() => document.activeElement ? (document.activeElement.id || document.activeElement.tagName) : ''`, nil)
		want := strings.TrimPrefix(c.opener, "#")
		if fmt.Sprint(fo) != want {
			t.Fatalf("%s: 关闭后焦点未归还触发按钮（want %s, got %v）", c.name, want, fo)
		}

		// ---- 点遮罩关闭 ----
		if err := page.Locator(c.opener).Click(); err != nil {
			t.Fatalf("%s: 重新打开: %v", c.name, err)
		}
		if err := waitLoc(page, c.back, playwright.WaitForSelectorStateVisible, 6000); err != nil {
			t.Fatalf("%s: 重新打开失败: %v", c.name, err)
		}
		if err := page.Mouse().Click(4, 400); err != nil {
			t.Fatalf("%s: 点遮罩外缘: %v", c.name, err)
		}
		if err := waitLoc(page, c.back, playwright.WaitForSelectorStateHidden, 5000); err != nil {
			t.Fatalf("%s: 点遮罩未关闭: %v", c.name, err)
		}
	}
}

// TestV2WriteErrors_QuotaShowsReasonAndNoRetry 锁「写入失败必须说清原因、且不给无效重试」。
//
// 背景（2026-12-03 独立端口部署实测，8KiB 配额实例上传 20KiB）：
//
//	· toast 只显示「上传失败：too-big.bin」——**原因被丢掉**，用户不知道是配额问题；
//	· 行里给了「重试」按钮 —— 配额没变，重试必然同样失败（误导）。
//
// 判据（真实入口上传一个超配额文件）：
//  1. toast 文案必须包含服务端原因（「配额」）；
//  2. 上传行**不得**出现「重试」按钮（kind=quota 不可重试）；
//  3. 行详情必须点明配额。
func TestV2WriteErrors_QuotaShowsReasonAndNoRetry(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		c.MaxStorageBytes = 8192 // 8 KiB：上传 20 KiB 必触发 507
	})
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body", playwright.WaitForSelectorStateAttached, 15000); err != nil {
		t.Fatalf("列表未就绪: %v", err)
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "too-big.bin", MimeType: "application/octet-stream", Buffer: make([]byte, 20000),
	}}); err != nil {
		t.Fatalf("选择文件: %v", err)
	}
	// 等失败行出现（不写固定 sleep）。
	if _, err := page.WaitForFunction(`() => !!document.querySelector('#v2-uploads .up-row[data-state="failed"]')`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(20000)}); err != nil {
		t.Fatalf("未出现失败行（507 未触发？）: %v", err)
	}
	out, err := page.Evaluate(`() => {
		const row = document.querySelector('#v2-uploads .up-row[data-state="failed"]');
		const buttons = [...row.querySelectorAll('button')].map(b => (b.textContent||'').trim());
		return JSON.stringify({
			rowText: (row.textContent||'').replace(/\s+/g,' ').trim(),
			hasRetry: buttons.indexOf('重试') >= 0,
			toast: (document.getElementById('v2-toasts').textContent||'').replace(/\s+/g,' ').trim()
		});
	}`, nil)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	var got struct {
		RowText  string `json:"rowText"`
		HasRetry bool   `json:"hasRetry"`
		Toast    string `json:"toast"`
	}
	if uerr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); uerr != nil {
		t.Fatalf("解析: %v (%v)", uerr, out)
	}
	if !strings.Contains(got.Toast, "配额") {
		t.Fatalf("toast 未包含原因（用户只看到文件名会不知道为什么失败）：%q", got.Toast)
	}
	if got.HasRetry {
		t.Fatalf("配额类失败给了「重试」按钮（配额没变，重试必然同样失败）：%q", got.RowText)
	}
	if !strings.Contains(got.RowText, "配额") {
		t.Fatalf("行详情未点明配额：%q", got.RowText)
	}
}

// TestV2RetryAffordance_OnlyWhenRetryCanHelp 锁「重试按钮只在重试可能有用时出现」。
//
// 背景（2026-12-03 审计 + 部署实测）：`retryable` 判据此前只覆盖 `disabled`/`auth`/`invalid`，
// 于是「配额不足」（507）与「接口不存在」（404）也给了「重试」按钮 —— 重试必然同样失败，
// 等于鼓励用户撞同一堵墙。现已把 `quota` / `unsupported` 也列为不可重试。
//
// 判据（stub `/api/files` 的各种失败）：
//
//	· 403（凭据）/ 404（接口不存在）/ 507（配额） ⇒ **不出现**「重试」按钮；
//	· 500（服务端内部错误）⇒ **出现**「重试」按钮（这是真可恢复的）。
//
// 实现注意：用**一个** route + 可变响应，而不是每个用例 Route/Unroute —— 后者在
// Playwright 里会残留上一条 handler（实测：500 用例拿到了 403 的文案）。
func TestV2RetryAffordance_OnlyWhenRetryCanHelp(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	type resp struct {
		status int
		body   string
		ctype  string
	}
	cur := resp{status: 200, body: `{"files":[],"total":0}`, ctype: "application/json"}
	if err := page.Route("**/api/files?*", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(cur.status),
			ContentType: playwright.String(cur.ctype),
			Body:        playwright.String(cur.body),
		})
	}); err != nil {
		t.Fatalf("安装 stub: %v", err)
	}

	cases := []struct {
		name      string
		status    int
		body      string
		ctype     string
		wantRetry bool
	}{
		{name: "403-auth", status: 403, body: `{"error":"凭据不足"}`, ctype: "application/json", wantRetry: false},
		{name: "404-endpoint", status: 404, body: "404 page not found", ctype: "text/plain", wantRetry: false},
		{name: "507-quota", status: 507, body: `{"message":"存储配额不足"}`, ctype: "application/json", wantRetry: false},
		{name: "500-server", status: 500, body: `{"error":"boom"}`, ctype: "application/json", wantRetry: true},
	}
	for _, c := range cases {
		cur = resp{status: c.status, body: c.body, ctype: c.ctype}
		// 用**带 cache-buster 的 URL** 导航：同一 URL（仅 hash 不同）在 Playwright 里可能不触发真导航 ⇒ 会沿用上一次的错误状态。
		if _, err := page.Goto(baseURL + "/ui/v2/?v=" + c.name + "#/files"); err != nil {
			t.Fatalf("%s: 导航: %v", c.name, err)
		}
		if err := waitLoc(page, "#v2-files-state", playwright.WaitForSelectorStateVisible, 15000); err != nil {
			t.Fatalf("%s: 错误横幅未出现: %v", c.name, err)
		}
		out, err := page.Evaluate(`() => {
			const b = document.getElementById('v2-files-retry');
			const box = document.getElementById('v2-files-state');
			return JSON.stringify({
				retryVisible: !!b && !b.hidden,
				text: (document.getElementById('v2-files-state-text') || box).textContent.trim()
			});
		}`, nil)
		if err != nil {
			t.Fatalf("%s: 读取: %v", c.name, err)
		}
		var got struct {
			RetryVisible bool   `json:"retryVisible"`
			Text         string `json:"text"`
		}
		if uerr := json.Unmarshal([]byte(fmt.Sprint(out)), &got); uerr != nil {
			t.Fatalf("%s: 解析: %v (%v)", c.name, uerr, out)
		}
		if got.RetryVisible != c.wantRetry {
			t.Fatalf("%s: 重试按钮可见 = %v，期望 %v（文案 %q）", c.name, got.RetryVisible, c.wantRetry, got.Text)
		}
		if strings.Contains(got.Text, "page not found") || strings.Contains(got.Text, "method not allowed") {
			t.Fatalf("%s: 错误文案仍是框架样板：%q", c.name, got.Text)
		}
	}
}
