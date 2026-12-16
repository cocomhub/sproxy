// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/mxschmitt/playwright-go"
)

// TestV2Onboarding_ZeroCredsWelcomeSimpleRegisterAndUpload 锁首次使用引导主闭环：
// 零凭据 401 首屏 → 欢迎卡（不显示 401 空表）→ 弹层注册简单 AK/SK → 一次性凭据展示 →
// 准备存储 → 去文件页上传第一个文件 → 自动完成 + 偏好落盘 → 刷新不再自动弹。
func TestV2Onboarding_ZeroCredsWelcomeSimpleRegisterAndUpload(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		// 首个注册走回环门禁；关闭匿名回环兜底以便未登录请求得到 401 → 展示欢迎卡。
		c.AllowInsecureLoopback = false
	})
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("goto v2: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding-welcome", playwright.WaitForSelectorStateVisible, 30000); err != nil {
		t.Fatalf("零凭据首屏应显示欢迎配置卡: %v", err)
	}
	if vis, _ := page.Locator("#v2-files-card").IsVisible(); vis {
		t.Fatal("零凭据首屏不应显示 401 文件表格卡片")
	}

	if err := page.Locator("#v2-onboarding-welcome-register").Click(); err != nil {
		t.Fatalf("click welcome register: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("引导弹层未打开: %v", err)
	}
	// EN 模式：弹层全部重新渲染后不得残留中文；再切回中文继续。
	if _, err := page.Evaluate("() => { window.v2i18n.setLang('en'); return true; }"); err != nil {
		t.Fatalf("switch to EN: %v", err)
	}
	if _, err := page.WaitForFunction(`() => {
		const m = document.getElementById('v2-onboarding');
		return m && !/[\u4e00-\u9fa5]/.test(m.innerText);
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		txt, _ := page.Locator("#v2-onboarding").InnerText()
		t.Fatalf("英文模式引导弹层残留中文:\n%s", txt)
	}
	if _, err := page.Evaluate("() => { window.v2i18n.setLang('zh'); return true; }"); err != nil {
		t.Fatalf("switch back to ZH: %v", err)
	}
	if err := page.Locator("#v2-onb-reg-owner").Fill("e2e-onboard"); err != nil {
		t.Fatalf("fill owner: %v", err)
	}
	resp, err := page.ExpectResponse("**/api/credentials/register", func() error {
		return page.Locator("#v2-onb-register").Click()
	}, playwright.PageExpectResponseOptions{Timeout: e2eTimeout()})
	if err != nil {
		t.Fatalf("未观察到注册请求: %v", err)
	}
	var reg struct {
		AK     string `json:"ak"`
		SK     string `json:"sk"`
		SkeyID string `json:"skey_id"`
	}
	if jerr := resp.JSON(&reg); jerr != nil {
		t.Fatalf("解析注册响应: %v", jerr)
	}
	if reg.AK == "" || reg.SK == "" || reg.SkeyID == "" {
		t.Fatalf("简单模式注册响应缺字段: %+v", reg)
	}
	if err := waitLoc(page, "#v2-onb-reg-result", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("注册结果区未显示: %v", err)
	}
	resTxt, _ := page.Locator("#v2-onb-reg-result").InnerText()
	if !strings.Contains(resTxt, reg.SK) || !strings.Contains(resTxt, reg.SkeyID) {
		t.Fatalf("注册结果必须展示一次性 Secret/Key ID:\n%s", resTxt)
	}
	if cnt, _ := page.Locator("#v2-onb-reg-result button").Count(); cnt < 3 {
		t.Fatalf("一次性凭据字段应各带复制按钮（实际按钮数=%d）", cnt)
	}
	// 切语言/身份/卷刷新事件不得清掉一次性 Secret（结果必须由状态重建）。
	if _, err := page.Evaluate(`() => {
		window.v2i18n && window.v2i18n.setLang && window.v2i18n.setLang('en');
		document.dispatchEvent(new CustomEvent('v2:volumes'));
		document.dispatchEvent(new CustomEvent('v2:identity'));
		window.dispatchEvent(new Event('v2:lang'));
		return true;
	}`, nil); err != nil {
		t.Fatalf("触发重渲染事件: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-reg-result", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("重渲染后注册结果区消失: %v", err)
	}
	resAfter, _ := page.Locator("#v2-onb-reg-result").InnerText()
	if !strings.Contains(resAfter, reg.SK) || !strings.Contains(resAfter, reg.SkeyID) {
		t.Fatalf("重渲染后一次性 Secret/Key ID 丢失: %s", resAfter)
	}
	if cnt, _ := page.Locator("#v2-onb-reg-result button").Count(); cnt < 3 {
		t.Fatalf("重渲染后一次性凭据字段复制按钮丢失（实际=%d）", cnt)
	}
	if _, err := page.Evaluate(`() => { window.v2i18n && window.v2i18n.setLang && window.v2i18n.setLang('zh'); return true; }`, nil); err != nil {
		t.Fatalf("切回中文: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-reg-continue", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("简单模式自动保存校验后应出现继续按钮: %v", err)
	}
	for _, kv := range [][2]string{
		{"sproxy_access_key", reg.AK},
		{"sproxy_access_key_secret", reg.SK},
		{"sproxy_access_key_id", reg.SkeyID},
	} {
		got, eerr := page.Evaluate("k => sessionStorage.getItem(k)", kv[0])
		if eerr != nil {
			t.Fatalf("read %s: %v", kv[0], eerr)
		}
		if s, _ := got.(string); s != kv[1] {
			t.Fatalf("%s = %q, want %q", kv[0], s, kv[1])
		}
	}

	if err := page.Locator("#v2-onb-reg-continue").Click(); err != nil {
		t.Fatalf("click continue after register: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-storage-continue", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("注册后应进入准备存储步骤: %v", err)
	}
	prog, _ := page.Locator("#v2-onboarding-progress").InnerText()
	if !strings.Contains(prog, "2/3") {
		t.Fatalf("准备存储步骤进度应显示 2/3，实际 %q", prog)
	}
	if err := page.Locator("#v2-onb-storage-continue").Click(); err != nil {
		t.Fatalf("click storage continue: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-go-upload", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("应进入上传验证步骤: %v", err)
	}
	if err := page.Locator("#v2-onb-go-upload").Click(); err != nil {
		t.Fatalf("click go upload: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("去上传后应关闭引导弹层: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding-verify-hint", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件页应显示首次上传提示条: %v", err)
	}
	if vis, _ := page.Locator("#v2-files-card").IsVisible(); !vis {
		t.Fatal("登录后文件卡片应恢复显示")
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "first.txt", MimeType: "text/plain", Buffer: []byte("onboarding first file"),
	}}); err != nil {
		t.Fatalf("上传首文件: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"first.txt\"]", playwright.WaitForSelectorStateVisible, 30000); err != nil {
		t.Fatalf("首文件未出现在列表: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding-verify-hint", playwright.WaitForSelectorStateHidden, 10000); err != nil {
		t.Fatalf("上传成功后提示条应自动隐藏: %v", err)
	}
	key := "sproxy_v2_onboarding_v1:" + reg.AK
	raw, eerr := page.Evaluate("k => localStorage.getItem(k)", key)
	if eerr != nil {
		t.Fatalf("read onboarding prefs: %v", eerr)
	}
	var prefs struct {
		CompletedAt int64 `json:"completedAt"`
	}
	if s, _ := raw.(string); s == "" || json.Unmarshal([]byte(s), &prefs) != nil || prefs.CompletedAt <= 0 {
		t.Fatalf("上传首文件后应写入 completedAt，实际 %q", raw)
	}
	if _, err := page.Reload(playwright.PageReloadOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if err := waitLoc(page, "#v2-files-card", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("reload 后文件卡片未显示: %v", err)
	}
	if _, err := page.WaitForFunction(`() => document.getElementById('v2-onboarding').hidden === true`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatal("已完成引导后刷新不应自动弹出向导")
	}
}

// TestV2Onboarding_TOTPRegisterAndDismissReopen 锁 TOTP 分支：注册展示 Base32/二维码 →
// 下一步切 TOTP 登录 → 动态码登录成功 → 存储步骤；以及「稍后再说」后不自动弹、入口可重开。
func TestV2Onboarding_TOTPRegisterAndDismissReopen(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		c.Registration.ForceTOTP = true
		c.AllowInsecureLoopback = false
	})
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("goto v2: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding-welcome", playwright.WaitForSelectorStateVisible, 30000); err != nil {
		t.Fatalf("欢迎卡未显示: %v", err)
	}
	if err := page.Locator("#v2-onboarding-welcome-register").Click(); err != nil {
		t.Fatalf("click register welcome: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-reg-owner", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("注册表单未显示: %v", err)
	}
	if err := page.Locator("#v2-onb-reg-owner").Fill("e2e-totp-onboard"); err != nil {
		t.Fatalf("fill owner: %v", err)
	}
	resp, err := page.ExpectResponse("**/api/credentials/register", func() error {
		return page.Locator("#v2-onb-register").Click()
	}, playwright.PageExpectResponseOptions{Timeout: e2eTimeout()})
	if err != nil {
		t.Fatalf("未观察到注册请求: %v", err)
	}
	var reg struct {
		AK           string `json:"ak"`
		Base32Secret string `json:"base32_secret"`
	}
	if jerr := resp.JSON(&reg); jerr != nil {
		t.Fatalf("解析 TOTP 注册响应: %v", jerr)
	}
	if reg.AK == "" || reg.Base32Secret == "" {
		t.Fatalf("TOTP 注册响应缺字段: %+v", reg)
	}
	if err := waitLoc(page, "#v2-onb-reg-result", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("TOTP 注册结果未显示: %v", err)
	}
	if cnt, _ := page.Locator("#v2-onb-reg-qr svg").Count(); cnt < 1 {
		t.Fatalf("TOTP 注册结果应渲染二维码（svg=%d）", cnt)
	}
	// TOTP 一次性 Base32/二维码同样必须抵抗语言切换等重渲染。
	if _, err := page.Evaluate(`() => {
		window.v2i18n && window.v2i18n.setLang && window.v2i18n.setLang('en');
		document.dispatchEvent(new CustomEvent('v2:volumes'));
		window.dispatchEvent(new Event('v2:lang'));
		return true;
	}`, nil); err != nil {
		t.Fatalf("TOTP 触发重渲染事件: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-reg-result", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("TOTP 重渲染后注册结果区消失: %v", err)
	}
	totpTxt, _ := page.Locator("#v2-onb-reg-result").InnerText()
	if !strings.Contains(totpTxt, reg.Base32Secret) {
		t.Fatalf("TOTP 重渲染后 Base32 密钥丢失: %s", totpTxt)
	}
	if cnt, _ := page.Locator("#v2-onb-reg-qr svg").Count(); cnt < 1 {
		t.Fatalf("TOTP 重渲染后二维码丢失（svg=%d）", cnt)
	}
	if _, err := page.Evaluate(`() => { window.v2i18n && window.v2i18n.setLang && window.v2i18n.setLang('zh'); return true; }`, nil); err != nil {
		t.Fatalf("TOTP 切回中文: %v", err)
	}
	if err := page.Locator("#v2-onb-reg-continue").Click(); err != nil {
		t.Fatalf("下一步切 TOTP 登录: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-totp-login", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("未显示 TOTP 登录按钮: %v", err)
	}
	akVal, _ := page.Locator("#v2-onb-totp-ak").InputValue()
	if akVal != reg.AK {
		t.Fatalf("TOTP 登录 AK 预填 = %q, want %q", akVal, reg.AK)
	}
	if err := page.Locator("#v2-onb-totp-code").Fill(totpCodeFromBase32(t, reg.Base32Secret)); err != nil {
		t.Fatalf("fill totp code: %v", err)
	}
	if err := page.Locator("#v2-onb-totp-login").Click(); err != nil {
		t.Fatalf("click totp login: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-storage-continue", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("TOTP 登录后应进入准备存储: %v", err)
	}
	if err := page.Locator("#v2-onboarding-close").Click(); err != nil {
		t.Fatalf("click later: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("稍后再说后弹层未关闭: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding-open", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("关闭后文件页应显示首次引导入口: %v", err)
	}
	if _, err := page.Reload(playwright.PageReloadOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding-open", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("刷新后首次引导入口应可见: %v", err)
	}
	if _, err := page.WaitForFunction(`() => document.getElementById('v2-onboarding').hidden === true`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatal("已稍后再说后刷新不应自动弹出向导")
	}
	if err := page.Locator("#v2-onboarding-open").Click(); err != nil {
		t.Fatalf("入口重开失败: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("入口点击后向导未打开: %v", err)
	}
}

// TestV2Onboarding_OptionalSecretAndEncryptedVolume 锁准备存储步骤的可选动作：
// 复用既有 Secret 创建弹窗（一次性展示）与 schema 驱动建卷弹窗（预设 secretdata/default/）。
func TestV2Onboarding_OptionalSecretAndEncryptedVolume(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		c.AllowInsecureLoopback = false
	})
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("goto v2: %v", err)
	}
	if err := waitLoc(page, "#v2-onboarding-welcome", playwright.WaitForSelectorStateVisible, 30000); err != nil {
		t.Fatalf("欢迎卡未显示: %v", err)
	}
	if err := page.Locator("#v2-onboarding-welcome-login").Click(); err != nil {
		t.Fatalf("open login tab: %v", err)
	}
	if err := page.Locator("#v2-onb-tab-register").Click(); err != nil {
		t.Fatalf("switch register tab: %v", err)
	}
	if err := page.Locator("#v2-onb-reg-owner").Fill("e2e-opt"); err != nil {
		t.Fatalf("fill owner: %v", err)
	}
	if err := page.Locator("#v2-onb-register").Click(); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-reg-continue", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("register continue not visible: %v", err)
	}
	if err := page.Locator("#v2-onb-reg-continue").Click(); err != nil {
		t.Fatalf("continue to storage: %v", err)
	}
	if err := waitLoc(page, "#v2-onb-create-secret", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("storage optional actions missing: %v", err)
	}
	if err := page.Locator("#v2-onb-create-secret").Click(); err != nil {
		t.Fatalf("open create secret: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-input", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("secret dialog not visible: %v", err)
	}
	if err := page.Locator("#v2-confirm-input").Fill("onbkey"); err != nil {
		t.Fatalf("fill secret name: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("submit secret: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-copy", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("one-time secret show not visible: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("close secret show: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("secret show still visible: %v", err)
	}
	// 创建加密卷：打开复用建卷弹窗并预选 secretdata；E2E 测试服务端未注册外部后端，
	// 因此这里只锁弹窗打开与类型预设（真实字段渲染由部署验证/volumes-console 单测覆盖）。
	if err := page.Locator("#v2-onb-create-volume").Click(); err != nil {
		t.Fatalf("open create volume: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-type", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("volume dialog not visible: %v", err)
	}
	if typ, _ := page.Locator("#v2-vc-type").InputValue(); typ != "secretdata" {
		t.Fatalf("volume type preset = %q, want secretdata", typ)
	}
	if err := page.Locator("[data-vc=cancel]").Click(); err != nil {
		t.Fatalf("cancel volume dialog: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-type", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("volume dialog did not close: %v", err)
	}
}

// TestV2Onboarding_ExistingWorkspaceNoAutoPopup 已有文件的既有用户：不自动弹向导，也不显示欢迎卡。
func TestV2Onboarding_ExistingWorkspaceNoAutoPopup(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServer(t)
	defer cleanup()
	if code, body := seedUploadMultipart(t, baseURL, "", "existing.txt", []byte("already here")); code != 200 {
		t.Fatalf("seed upload: %d %s", code, body)
	}

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("goto v2: %v", err)
	}
	if err := waitLoc(page, "#v2-files-card", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("既有用户文件卡片未显示: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"existing.txt\"]", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("既有文件未显示: %v", err)
	}
	if vis, _ := page.Locator("#v2-onboarding-welcome").IsVisible(); vis {
		t.Fatal("已认证用户不应显示欢迎卡")
	}
	if _, err := page.WaitForFunction(`() => document.getElementById('v2-onboarding').hidden === true`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatal("已有文件的既有用户不应自动弹出首次引导")
	}
}
