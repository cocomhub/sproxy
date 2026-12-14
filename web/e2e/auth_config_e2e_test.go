// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// auth_config_e2e_test.go — 登录/注册 + 存储配置 + 卷下拉 Web UI 真交互 E2E
// （PR-F2 任务 5）。
//
// 无凭据模型红线：首次注册会令凭据 ring 非空，此后该 server 实例的匿名 loopback 请求
// 一律 401——凭据类用例必须自包含（独立 server 实例 + 全部交互经已建立的签名会话）。
// 签名链路的判据统一为「后续请求的 Authorization 头 = SproxySig v=2 ...」。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/mxschmitt/playwright-go"
)

// TestAuth_RegisterTOTP_AndLogin UI 注册（TOTP）+ 算码登录 + 签名请求（自包含 server）。
func TestAuth_RegisterTOTP_AndLogin(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		// TOTP 分支：注册只下发 otpauth_uri/base32_secret（无 sk），须走 TOTP 登录。
		c.Registration.ForceTOTP = true
	})
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")
	openLoginModal(t, page, "")
	// 切注册面板并填 owner。
	reg := registerViaUI(t, page, "e2e-owner")
	if !strings.HasPrefix(reg.AK, "ak-") {
		t.Errorf("ak = %q, want 前缀 ak-", reg.AK)
	}
	if reg.Admin {
		t.Error("首个注册者注册响应 admin=true, want false（pending 未提交不授 admin）")
	}

	// DOM：注册结果展示 AK + base32 + 客户端 QR 渲染。
	assertRegisterResultDOM(t, page, reg)

	// 登录：切登录面板 → 填 AK + 同进程即时算的 TOTP 码 → 提交。
	fillTOTPLogin(t, page, reg.AK, reg.Base32Secret)
	// 登录成功后 applyWebLoginKeys → refreshList，该请求必须带 SproxySig 签名头
	// （凭据生效后可能走隧道模式 → 以「任一带签名外发请求」为判据）。
	rec := recordSignedRequests(page)
	base := rec.count()
	if clickErr := page.Locator("#do-login-btn").Click(); clickErr != nil {
		t.Fatalf("click do-login-btn: %v", clickErr)
	}
	if rec.waitIncrease(base, 10000) == "" {
		t.Fatalf("登录后未观察到带 SproxySig v=2 签名的请求（登录/签名链路未接通？）")
	}

	// DOM：sessionStorage 三键写入且弹窗关闭。
	assertLoginSessionStorage(t, page, reg.AK)
}

// assertRegisterResultDOM 断言注册结果区展示 AccessKey + base32_secret + 客户端 QR 渲染。
func assertRegisterResultDOM(t *testing.T, page playwright.Page, reg uiRegisterResult) {
	t.Helper()
	if werr := waitLoc(page, "#register-result", playwright.WaitForSelectorStateVisible, 8000); werr != nil {
		t.Fatalf("注册结果区未显示: %v", werr)
	}
	resultTxt, _ := page.Locator("#register-result").InnerText()
	if !strings.Contains(resultTxt, "AccessKey") {
		t.Errorf("注册结果缺 AccessKey 文案:\n%s", resultTxt)
	}
	if !strings.Contains(resultTxt, reg.Base32Secret) {
		t.Errorf("注册结果未展示 base32_secret:\n%s", resultTxt)
	}
	if cnt, _ := page.Locator("#qr-register svg").Count(); cnt < 1 {
		t.Errorf("QR svg 数 = %d, want >= 1（客户端二维码未渲染）", cnt)
	}
}

// assertLoginSessionStorage 断言登录成功后 sessionStorage 三键写入且 #login-modal 关闭。
func assertLoginSessionStorage(t *testing.T, page playwright.Page, wantAK string) {
	t.Helper()
	akVal, err := page.Evaluate("sessionStorage.getItem('sproxy_access_key')")
	if err != nil {
		t.Fatalf("读取 sessionStorage ak: %v", err)
	}
	if akVal != wantAK {
		t.Errorf("sessionStorage sproxy_access_key = %v, want %q", akVal, wantAK)
	}
	secretVal, _ := page.Evaluate("sessionStorage.getItem('sproxy_access_key_secret')")
	if s, ok := secretVal.(string); !ok || s == "" {
		t.Errorf("sessionStorage sproxy_access_key_secret 为空或非字符串: %v", secretVal)
	}
	idVal, _ := page.Evaluate("sessionStorage.getItem('sproxy_access_key_id')")
	if s, ok := idVal.(string); !ok || s == "" {
		t.Errorf("sessionStorage sproxy_access_key_id 为空或非字符串: %v", idVal)
	}
	if vis, _ := page.Locator("#login-modal").IsVisible(); vis {
		t.Error("登录成功后 #login-modal 应关闭")
	}
}

// TestAuth_SaveKeysSigns auth-bar 保存 AK/SK → 后续请求带签名（自包含 server）。
func TestAuth_SaveKeysSigns(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	// Go 侧先注册（简单分支返回 sk），使 ring 非空——页面须靠 auth-bar 保存凭据才能访问。
	reg := registerSimpleOwner(t, baseURL)

	page, stop := pageFixture(t)
	defer stop()

	// v2 协议签名头必传 skey-id=：页面加载前预置 sessionStorage，使全局 accessKeyID
	// 读到注册下发的 skey_id（auth-bar 无 id 输入，保存后沿用该值）。
	presetSkeyID(t, page, baseURL, reg)

	if err := page.Locator("#accessKey").Fill(reg.AK); err != nil {
		t.Fatalf("fill accessKey: %v", err)
	}
	if err := page.Locator("#token").Fill(reg.SK); err != nil {
		t.Fatalf("fill token: %v", err)
	}
	if err := page.Locator("#save-access-btn").Click(); err != nil {
		t.Fatalf("click save-access-btn: %v", err)
	}

	// DOM：saveAccessKeys 写入 sessionStorage 三键（id 沿用预置 skey_id）。
	assertAuthBarStorage(t, page, reg)

	// 网络：点刷新 → 必带 SproxySig v=2 签名头（直连 GET /api/files 或隧道 POST /tunnel）。
	rec := recordSignedRequests(page)
	base := rec.count()
	if rerr := page.Locator("#refresh-btn").Click(); rerr != nil {
		t.Fatalf("click refresh-btn: %v", rerr)
	}
	if rec.waitIncrease(base, 10000) == "" {
		t.Fatalf("刷新未观察到带 SproxySig v=2 签名的请求（保存的凭据未参与签名）")
	}

	// 渲染：不再停留在 401 错误态（列表渲染成功——非仅文本消失，正向断言）。
	// 时序：先等“请求失败”可能残留的文本消失，再等列表进入渲染完成态
	// （“暂无文件”空态或表格行出现，而非“加载中”/“请求失败”）。
	waitTextGone(t, page, "#file-list", "请求失败", 8000)
	waitListRendered(t, page, 10000)
}

// simpleRegisterResult 是 Go 侧简单注册（非 TOTP，下发 sk）响应字段。
type simpleRegisterResult struct {
	AK     string `json:"ak"`
	SK     string `json:"sk"`
	SkeyID string `json:"skey_id"`
}

// registerSimpleOwner Go 侧注册 owner（简单分支返回 sk），使凭据 ring 非空。
func registerSimpleOwner(t *testing.T, baseURL string) simpleRegisterResult {
	t.Helper()
	resp, err := testutil.HTTPPost(baseURL+"/api/credentials/register", "application/json",
		strings.NewReader(`{"owner":"bar-owner"}`))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register status = %d, want 200", resp.StatusCode)
	}
	var reg simpleRegisterResult
	if jerr := json.NewDecoder(resp.Body).Decode(&reg); jerr != nil {
		t.Fatalf("解析注册响应: %v", jerr)
	}
	if reg.AK == "" || reg.SK == "" {
		t.Fatalf("简单注册应返回 ak 与 sk，实际 ak=%q sk 长度=%d", reg.AK, len(reg.SK))
	}
	return reg
}

// presetSkeyID v2 协议签名头必传 skey-id=：页面加载前预置 sessionStorage，使全局
// accessKeyID 读到注册下发的 skey_id（auth-bar 无 id 输入，保存后沿用该值）。
// 无 skey_id（SkeyID 为空）时直接导航并等 auth-bar 渲染即可。
func presetSkeyID(t *testing.T, page playwright.Page, baseURL string, reg simpleRegisterResult) {
	t.Helper()
	if reg.SkeyID == "" {
		page.Goto(baseURL + "/ui/")
		if err := waitLoc(page, "#accessKey", playwright.WaitForSelectorStateVisible, 8000); err != nil {
			t.Fatalf("auth-bar 未渲染: %v", err)
		}
		return
	}
	if _, serr := page.Goto(baseURL+"/ui/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); serr != nil {
		t.Fatalf("首次导航: %v", serr)
	}
	// 三键一起预置（app.js 仅在 sproxy_access_key 存在时保留 id；缺 ak 会清空）。
	//
	// **不用 `location.reload()`**（flake 修复）：在 `Evaluate` 里触发 reload 会与脚本返回
	// 值竞争——页面可能在 `Evaluate` 解析结果前开始卸载，报「Execution context was destroyed」；
	// 且随后的 `waitLoc` 可能匹配到**旧文档**里仍挂着的 `#accessKey`（reload 尚未替换 DOM），
	// 用例于是继续在旧页面上操作 ⇒ 后续 `Fill`/`Click` 落在已销毁的上下文，表现为
	// 保存值异常（实测 CI 出现 `sproxy_access_key` 变成重复拼接）。改用 Playwright 的
	// `Reload`：它等导航完成才返回，无竞态。
	js := "sessionStorage.setItem('sproxy_access_key', '" + reg.AK + "');" +
		"sessionStorage.setItem('sproxy_access_key_secret', '" + reg.SK + "');" +
		"sessionStorage.setItem('sproxy_access_key_id', '" + reg.SkeyID + "');"
	if _, eerr := page.Evaluate(js); eerr != nil {
		t.Fatalf("预置 skey-id: %v", eerr)
	}
	if _, rerr := page.Reload(playwright.PageReloadOptions{WaitUntil: playwright.WaitUntilStateLoad}); rerr != nil {
		t.Fatalf("reload: %v", rerr)
	}
	// reload 后回到 auth-bar（凭据 id 已入 sessionStorage）。
	if werr := waitLoc(page, "#accessKey", playwright.WaitForSelectorStateVisible, 8000); werr != nil {
		t.Fatalf("reload 后 auth-bar 未渲染: %v", werr)
	}
}

// assertAuthBarStorage 断言 auth-bar 保存后 sessionStorage 三键与注册值一致。
func assertAuthBarStorage(t *testing.T, page playwright.Page, reg simpleRegisterResult) {
	t.Helper()
	akVal, _ := page.Evaluate("sessionStorage.getItem('sproxy_access_key')")
	if akVal != reg.AK {
		t.Errorf("sessionStorage sproxy_access_key = %v, want %q", akVal, reg.AK)
	}
	secretVal, _ := page.Evaluate("sessionStorage.getItem('sproxy_access_key_secret')")
	if secretVal != reg.SK {
		t.Errorf("sessionStorage sproxy_access_key_secret = %v, want 注册下发的 sk", secretVal)
	}
	idVal, _ := page.Evaluate("sessionStorage.getItem('sproxy_access_key_id')")
	if idVal != reg.SkeyID {
		t.Errorf("手动保存后的 sproxy_access_key_id = %v, want %q（v2 签名必传 skey-id）", idVal, reg.SkeyID)
	}
}

// waitListRendered 正向断言文件列表已渲染完成：不再处于“加载中/请求失败”态，
// 出现“暂无文件”空态或表格行。
// 用于替代仅“文本消失”的消极断言（flake 根因：请求失败文本消失 ≠ 渲染成功）。
func waitListRendered(t *testing.T, page playwright.Page, timeoutMs float64) {
	t.Helper()
	var last string
	testutil.WaitFor(t, e2eWindow(timeoutMs), func() bool {
		txt, err := page.Locator("#file-list").InnerText()
		if err != nil {
			return false
		}
		last = txt
		// 渲染完成态：空态或表格行（含目录行）；既非“加载中”也非“请求失败”。
		if strings.Contains(txt, "加载中") || strings.Contains(txt, "请求失败") {
			return false
		}
		// 空态（“暂无文件”）或表格（含 .file-row/.dir-row）都算渲染成功。
		if strings.Contains(txt, "暂无文件") {
			return true
		}
		if n, cerr := page.Locator("#file-list .file-row, #file-list .dir-row").Count(); cerr == nil && n > 0 {
			return true
		}
		return false
	}, func() string { return "列表未渲染完成，最后观测: " + last })
}

// TestConfig_UpdateMaxStorage 配置面板：PUT /api/config body + 重拉后 input 值双证。
func TestConfig_UpdateMaxStorage(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")
	if err := page.Locator("#stats-btn").Click(); err != nil {
		t.Fatalf("click stats-btn: %v", err)
	}
	if err := waitLoc(page, "#stats-modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("stats-modal 未显示: %v", err)
	}
	// 切配置 tab → showConfig → GET /api/config 渲染面板。
	if err := page.Locator("#config-tab").Click(); err != nil {
		t.Fatalf("click config-tab: %v", err)
	}
	if err := waitLoc(page, "#cfg-max-storage", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("配置面板未渲染 #cfg-max-storage: %v", err)
	}

	if err := page.Locator("#cfg-max-storage").Fill("104857600"); err != nil {
		t.Fatalf("fill cfg-max-storage: %v", err)
	}

	// 更新：PUT /api/config，body {"max_storage_bytes":104857600}。
	req, err := page.ExpectRequest("**/api/config", func() error {
		return page.Locator("#cfg-update-storage").Click()
	}, playwright.PageExpectRequestOptions{Timeout: e2eTimeout()})
	if err != nil {
		t.Fatalf("未观察到 PUT /api/config（更新未接线？）: %v", err)
	}
	if got := req.Method(); got != "PUT" {
		t.Errorf("config update method = %q, want PUT", got)
	}
	var patch struct {
		MaxStorageBytes int64 `json:"max_storage_bytes"`
	}
	requestJSON(t, req, &patch)
	if patch.MaxStorageBytes != 104857600 {
		t.Errorf("PUT body max_storage_bytes = %d, want 104857600", patch.MaxStorageBytes)
	}

	// DOM：showConfig 重拉后输入框回填新值（重拉真实生效）；toast 提示已更新。
	var gotVal string
	testutil.WaitFor(t, 30*time.Second, func() bool {
		v, verr := page.Locator("#cfg-max-storage").InputValue()
		if verr == nil && v == "104857600" {
			gotVal = v
			return true
		}
		return false
	}, "配置项应在 UI 中刷新为 104857600")
	if gotVal != "104857600" {
		v, _ := page.Locator("#cfg-max-storage").InputValue()
		t.Fatalf("重拉后 #cfg-max-storage = %q, want 104857600（showConfig 未重拉/未生效）", v)
	}
	waitTextVisible(t, page, "#toast", "配置已更新", 5000)
}

// TestVolumes_SingleVolumeSelect 单卷（默认 testServer）下卷下拉 option 与 currentVolume() 接线。
func TestVolumes_SingleVolumeSelect(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	// 统一到红线 1（R2）：导航期捕获 initUploadVolumeSelect 触发的 GET /api/volumes，
	// 断言状态码后再断言 option 渲染（数据来自 API 而非静态 DOM）。
	volResp, err := page.ExpectResponse("**/api/volumes", func() error {
		_, gerr := page.Goto(baseURL+"/ui/", playwright.PageGotoOptions{Timeout: e2eTimeout()})
		return gerr
	}, playwright.PageExpectResponseOptions{Timeout: e2eTimeout()})
	if err != nil {
		t.Fatalf("未观察到导航触发的 GET /api/volumes: %v", err)
	}
	if got := volResp.Status(); got != http.StatusOK {
		t.Fatalf("GET /api/volumes status = %d, want 200", got)
	}
	// 默认卷 default 被填充。
	if werr := waitLoc(page, "#volume-select option[value='default']", playwright.WaitForSelectorStateAttached, 8000); werr != nil {
		t.Fatalf("默认卷 option 未填充: %v", werr)
	}

	got, err := volumeSelectOptions(page)
	if err != nil {
		t.Fatalf("读取 upload-volume options: %v", err)
	}
	if strings.Join(got, ",") != ",default" {
		t.Errorf("upload-volume options = %v, want [\"\" default]", got)
	}

	// 初始 auto，选择后 setVolumeContext 生效。
	cur, _ := page.Evaluate("currentVolume()")
	if cur != "" {
		t.Fatalf("默认 currentVolume() = %v, want \"\"（auto）", cur)
	}
	if _, serr := page.Locator("#volume-select").SelectOption(
		playwright.SelectOptionValues{Values: &[]string{"default"}}); serr != nil {
		t.Fatalf("select default 卷: %v", serr)
	}
	cur, _ = page.Evaluate("currentVolume()")
	if cur != "default" {
		t.Fatalf("选择后 currentVolume() = %v, want \"default\"（下拉 change 未接线 setVolumeContext）", cur)
	}
}

// TestAuth_RegisterSimpleMode_WebAutoLogin 锁定默认注册模式（`force_totp=false`，简单 AK/SK）的
// Web 全闭环：注册响应带 {ak, sk, skey_id}（SK 只返回一次），页面必须展示 Secret/Key ID 并
// **自动保存到本浏览器**（否则用户会得到不可登录的死凭据）；随后请求带 SproxySig 签名。
func TestAuth_RegisterSimpleMode_WebAutoLogin(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil) // 默认 force_totp=false
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/"); err != nil {
		t.Fatalf("打开旧版 UI: %v", err)
	}
	openLoginModal(t, page, "")
	if err := page.Locator("#register-tab").Click(); err != nil {
		t.Fatalf("click register-tab: %v", err)
	}
	if err := page.Locator("#register-owner").Fill("simple-owner"); err != nil {
		t.Fatalf("fill register-owner: %v", err)
	}
	resp, err := page.ExpectResponse("**/api/credentials/register", func() error {
		return page.Locator("#do-register-btn").Click()
	}, playwright.PageExpectResponseOptions{Timeout: e2eTimeout()})
	if err != nil {
		t.Fatalf("未观察到注册请求: %v", err)
	}
	var reg struct {
		AK     string `json:"ak"`
		SK     string `json:"sk"`
		SkeyID string `json:"skey_id"`
		Admin  bool   `json:"admin"`
	}
	if jerr := resp.JSON(&reg); jerr != nil {
		t.Fatalf("解析注册响应: %v", jerr)
	}
	if reg.SK == "" || reg.SkeyID == "" {
		t.Fatalf("简单模式注册响应应含 sk/skey_id（force_totp 默认 false）：%+v", reg)
	}
	// DOM：必须展示 Secret 与 Key ID（一次性），且不再宣称“用动态码登录”。
	if werr := waitLoc(page, "#register-result", playwright.WaitForSelectorStateVisible, 8000); werr != nil {
		t.Fatalf("注册结果区未显示: %v", werr)
	}
	txt, _ := page.Locator("#register-result").InnerText()
	if !strings.Contains(txt, reg.SK) || !strings.Contains(txt, reg.SkeyID) {
		t.Fatalf("注册结果必须展示只返回一次的 Secret/Key ID：\n%s", txt)
	}
	if strings.Contains(txt, "动态码登录") {
		t.Fatalf("简单模式不应再要求动态码登录：\n%s", txt)
	}
	// sessionStorage：自动保存三键（否则关闭后无法再登录）。
	for _, kv := range [][2]string{
		{"sproxy_access_key", reg.AK},
		{"sproxy_access_key_secret", reg.SK},
		{"sproxy_access_key_id", reg.SkeyID},
	} {
		got, eerr := page.Evaluate("k => sessionStorage.getItem(k)", kv[0])
		if eerr != nil {
			t.Fatalf("读取 %s: %v", kv[0], eerr)
		}
		if s, _ := got.(string); s != kv[1] {
			t.Fatalf("%s = %q, want %q（注册后必须自动保存）", kv[0], s, kv[1])
		}
	}
	// 关闭登录弹窗（一次性 Secret 已展示完毕），随后才能点到文件页的刷新。
	if err := page.Locator("#login-close-btn").Click(); err != nil {
		t.Fatalf("关闭登录弹窗: %v", err)
	}
	// 签名链路：自动登录后刷新必须带 SproxySig v2。
	rec := recordSignedRequests(page)
	base := rec.count()
	if err := page.Locator("#refresh-btn").Click(); err != nil {
		t.Fatalf("click refresh-btn: %v", err)
	}
	if rec.waitIncrease(base, 10000) == "" {
		t.Fatal("注册自动登录后刷新未带 SproxySig 签名（凭据未生效）")
	}
}
