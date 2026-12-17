// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// helpers_e2e_test.go 收录交互式 Web UI E2E 的共享 helper（服务启动、定位/文本等待、
// dialog 处理、上传 seed、TOTP 算码等）——各 helper 的职责与用法见其函数注释。helper 随
// 使用它的任务增量引入（避免尚未被引用的包级函数触发 lint `unused`）。
//
// 无凭据前提与既有 testServer 完全一致（CredentialTTL=-1 → ring 空 +
// AllowInsecureLoopback=true → loopback 兜底放行），保证既有用例语义不变。

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/otp"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/mxschmitt/playwright-go"
)

// seedUploadMultipart 用真实 multipart POST /upload（file 文件件 + 正确 X-File-Checksum）
// 写入内容，与浏览器前端同一条服务端写路径。vol 非空时附 volume 普通字段（显式卷路由，
// 受卷唯一性查重 409 约束）；vol 为空时**不带** volume 字段，等价前端 currentVolume()==""
// 的 auto 路由——同名再次上传会走 handleDuplicateFile 的覆盖写路径（Versioning.Enabled
// 时保存旧版本），这是产出版本历史的唯一真实途径。
// 返回 HTTP 状态与响应体。
func seedUploadMultipart(t *testing.T, baseURL, vol, filename string, content []byte) (int, string) {
	t.Helper()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if vol != "" {
		if err := mw.WriteField("volume", vol); err != nil {
			t.Fatalf("write volume field: %v", err)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, werr := fw.Write(content); werr != nil {
		t.Fatalf("write file body: %v", werr)
	}
	if cerr := mw.Close(); cerr != nil {
		t.Fatalf("close multipart: %v", cerr)
	}

	sum := sha256.Sum256(content)
	req, err := http.NewRequest(http.MethodPost, baseURL+"/upload", &buf)
	if err != nil {
		t.Fatalf("build upload request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-File-Checksum", hex.EncodeToString(sum[:]))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("seed upload request: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read upload response: %v", err)
	}
	return resp.StatusCode, string(body)
}

// testServerCfg 启动 sproxy 测试实例，允许调用方在启动前修改 cfg——用于
// ForceTOTP=true（TOTP 注册）、CloudDownloadAllowPrivate=true（回环云下载源）、
// 自定义 Volumes 等。无凭据前提与 testServer 完全一致（CredentialTTL=-1 +
// AllowInsecureLoopback=true），保证既有用例语义零回归。
func testServerCfg(t *testing.T, mutate func(cfg *server.Config)) (string, *server.Config, func()) {
	t.Helper()
	url, _, cfg, cleanup := testServerCfgWithHandlers(t, mutate)
	return url, cfg, cleanup
}

// testServerCfgWithHandlers 同 testServerCfg，但额外返回 *server.Handlers：供需要经**导出接缝**
// 注入子系统（如 syncmgr.Manager，与 cmd/sproxy 同款装配）的用例使用。
func testServerCfgWithHandlers(t *testing.T, mutate func(cfg *server.Config), optMut ...func(*server.RegisterRoutesOpts)) (string, *server.Handlers, *server.Config, func()) {
	t.Helper()

	tmpDir := t.TempDir()
	cfg := server.Default()
	cfg.StorageRoot = tmpDir
	cfg.Logging.Level = "error"
	// UI E2E 为无凭据场景（页面不带 SproxySig 凭据）：禁首启 anonymous 生成
	// （CredentialTTL=-1 → ring 空），并允许 loopback 无认证兜底（httptest 天然
	// 127.0.0.1）——v2 skey-id 必传下 Web 请求不带凭据即 401，UI E2E 需此兜底。
	cfg.CredentialTTL = -1
	cfg.AllowInsecureLoopback = true
	if mutate != nil {
		mutate(cfg)
	}

	var cfgPtr atomic.Pointer[server.Config]
	cfgPtr.Store(cfg)

	mux := http.NewServeMux()
	opts := server.RegisterRoutesOpts{
		Mux:     mux,
		CfgPtr:  &cfgPtr,
		Version: "e2e-test",
		BuildAt: "e2e-test",
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		// 登录黑盒测试需连发（注册+两次登录多次 nonce），默认 10/min 会过早 429
		// 干扰语义断言——注入高阈值瞬态（与 server 包测试同法）。
		TotpRateLimit:  1000000,
		LoginRateLimit: 1000000,
	}
	for _, m := range optMut {
		m(&opts)
	}
	h := server.RegisterRoutes(t.Context(), opts)

	ts := httptest.NewServer(h.Handler())
	return ts.URL, h, cfg, func() {
		ts.Close()
		h.Close()
		// 清理云端下载目录，防止 TempDir RemoveAll 失败
		os.RemoveAll(filepath.Join(tmpDir, ".__cloud__"))
		os.RemoveAll(filepath.Join(tmpDir, ".__downloads__"))
	}
}

// waitLoc 等待 selector 进入指定状态。
//
// 用 locator-based 等待替代已废弃的 Page.WaitForSelector（strict=false：First() 取首个，
// 等价旧 Page.WaitForSelector 的多匹配语义）。state 传 nil 表示 Playwright 默认（visible）。
//
// **窗口统一走 e2eWindow（下限 30s）**：522 个调用点原先各写 3000~20000ms，CI 慢机上
// 5s/8s 那批会偶发「元素还没渲染完就超时」——这正是本仓 UI e2e 最常见的一类 flake。
// 元素一出现就立即返回，所以放大窗口**不影响通过路径的耗时**，只在真失败时多等（可接受）。
func waitLoc(page playwright.Page, selector string, state *playwright.WaitForSelectorState, timeoutMs float64) error {
	ms := float64(e2eWindow(timeoutMs).Milliseconds())
	return page.Locator(selector).First().WaitFor(playwright.LocatorWaitForOptions{
		State:   state,
		Timeout: &ms,
	})
}

// respondDialogs 安装 page 级 dialog 处理器（常驻）。Playwright 默认 auto-dismiss，
// 未装处理器时 confirm() 返回 false → 点击 inert；所有 confirm/prompt 流程必须先装。
// 序列 dialog（批重命名 N 个 prompt）在 respond 内按 d.Message() 分派（Playwright
// 串行派发 dialog 事件，按消息无状态分派即安全）。
func respondDialogs(page playwright.Page, respond func(d playwright.Dialog)) {
	page.OnDialog(func(d playwright.Dialog) { respond(d) })
}

// totpCodeFromBase32 用 Go 侧 pkg/otp 对注册返回的 base32_secret（无 padding）算当前码。
// 服务端固定 30s 窗口：算码后须在同一进程内立即用于登录（避免跨 30s 边界过期）。
func totpCodeFromBase32(t *testing.T, secret string) string {
	t.Helper()
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatalf("base32 解码 %q: %v", secret, err)
	}
	code, err := otp.NewTOTP(raw).Code(time.Now())
	if err != nil {
		t.Fatalf("TOTP 算码: %v", err)
	}
	return code
}

// e2eTimeout 是 Playwright **动作级**超时（Click/Fill/Goto 等 `Timeout:` 字段）的统一取值。
//
// 为什么用一个常量而不是各调用点自带数字：仓里有 **519 处**内联
// `Timeout: playwright.Float(5000|8000|10000…)`，CI 慢机上 5s/8s 那批会偶发
// 「元素还没可交互就超时」。动作成功即返回，放大窗口**不影响通过路径**。
//
// 语义上等同于 `e2eWindow(0)`：下限 30s。
// 返回 *float64（与 playwright.Float(...) 同类型 ⇒ 可原地替换各选项的 Timeout 字段））。
func e2eTimeout() *float64 {
	ms := float64(e2eWindow(0).Milliseconds())
	return &ms
}

// e2eWindow 返回 UI e2e 的等待窗口：`max(timeoutMs, 30s)`。
//
// **下限只在这一处**：CI 慢机上 6-10s 的固定窗口会造成「偶发没渲染完」，是本仓 UI e2e
// 最常见的一类 flake；各调用点自带数字则必然漂移（此前 helper 与用例各写一份）。
func e2eWindow(timeoutMs float64) time.Duration {
	return max(time.Duration(timeoutMs)*time.Millisecond, 30*time.Second)
}

// waitTextVisible 等待 sel 的可见文本包含 want（**窗口下限 30s**，见 pollTextVisible）。
// 用于断言轮询类流程（如云下载每 3s 刷新）后出现的状态文案。
func waitTextVisible(t *testing.T, page playwright.Page, sel, want string, timeoutMs float64) {
	t.Helper()
	pollTextVisible(t, page, sel, want, timeoutMs, nil, "文本应出现")
}

// pollTextVisible 是「等文本出现」的**唯一轮询实现**：每次尝试前先执行 pre（可为 nil），
// 再读 sel 的 InnerText 判断是否包含 want。
//
// 窗口取 `max(timeoutMs, 30s)`：CI 慢机上 6-10s 的固定窗口会导致「偶发没渲染完」——
// 这是本仓 UI e2e 最常见的一类 flake（本轮已修多起）。**下限只在这一处**，避免各调用点
// 各写一个数字后漂移。
func pollTextVisible(t *testing.T, page playwright.Page, sel, want string, timeoutMs float64,
	pre func(), failPrefix string) {
	t.Helper()
	var last string
	testutil.WaitFor(t, e2eWindow(timeoutMs), func() bool {
		if pre != nil {
			pre()
		}
		txt, err := page.Locator(sel).InnerText()
		last = txt
		return err == nil && strings.Contains(txt, want)
	}, func() string { return failPrefix + "，最后观测: " + last })
}

// clickBatchAction 点击文件页的批量操作按钮。
//
// 窄屏（≤760px）下这些按钮收在 `#v2-more-actions` 折叠菜单里（首屏高度优化，体验审计 A4）；
// 宽屏直接平铺。助手自动按当前布局决定是否先展开菜单——用例只关心「点到了动作」。
func clickBatchAction(page playwright.Page, selector string) error {
	if err := waitLoc(page, selector, playwright.WaitForSelectorStateAttached, 10000); err != nil {
		return err
	}
	visible, err := page.Locator(selector).IsVisible()
	if err == nil && !visible {
		// 收起状态：展开「更多」菜单（窄屏折叠）。
		if cerr := page.Locator("#v2-more-toggle").Click(); cerr != nil {
			return cerr
		}
		if werr := waitLoc(page, selector, playwright.WaitForSelectorStateVisible, 5000); werr != nil {
			return werr
		}
	}
	return page.Locator(selector).Click()
}

// postJSON 发一个 JSON POST 并返回状态码与响应体（e2e 内联 helper）。
func postJSON(t *testing.T, url string, payload []byte) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// sha256HexBytes 返回 SHA-256 hex（delete checksum）。
func sha256HexBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// paneRoute 返回某控制台/系统分区所属的顶层路由（2026-12-07 IA 重构：控制台 / 系统 两域）。
func paneRoute(pane string) string {
	switch pane {
	case "tasks":
		// 任务表已迁到「传输」页（2026-12-09 片 4）。
		return "transfer"
	case "volumes", "cache", "mesh", "hub", "verify", "audit", "access", "config", "notify":
		return "system"
	default:
		return "console"
	}
}

// consoleSectionClick 通过**真实用户入口**切控制台分区：点「分区 ▾」→ 在浮层里点目标分区。
//
// 背景（2026-12-03 交互重构）：分区栏由「190px 常驻左栏」改为**默认收起的浮层**，
// 直接 `Locator("[data-cs=x]").Click()` 会因元素不可见而超时。所有用例都必须走这条真实
// 路径（而不是 JS `.click()` 绕过可见性）——否则「面板打不开」这类缺陷不会被任何用例发现。
func consoleSectionClick(page playwright.Page, section string) error {
	// 两域左栏（2026-12-07 重构）：控制台（概览/任务/分享/事项）与系统（卷/缓存池/Mesh/Hub/巡检/审计/接入/配置/通知）。
	systemSections := map[string]bool{
		"volumes": true, "cache": true, "mesh": true, "hub": true,
		"verify": true, "audit": true, "access": true, "config": true, "notify": true,
	}
	prefix := "v2-cs"
	route := "console"
	if systemSections[section] {
		prefix = "v2-sys"
		route = "system"
	}
	// 先切到该分区所属的顶层域（左栏在域面板里，跨域时必须先切面板）。
	if err := page.Locator(".nav[data-route=" + route + "]").Click(
		playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		return fmt.Errorf("进入 %s 域: %w", route, err)
	}
	item := `#` + prefix + `-nav button[data-cs="` + section + `"]`
	// 桌面（≥900px）左栏常驻可直接点；窄屏需先展开抽屉。
	if err := page.Locator(item).Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		if terr := page.Locator("#" + prefix + "-nav-toggle").Click(
			playwright.LocatorClickOptions{Timeout: e2eTimeout()}); terr != nil {
			return fmt.Errorf("展开左栏抽屉: %w", terr)
		}
		if err2 := page.Locator(item).Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err2 != nil {
			return fmt.Errorf("点分区 %s: %w", section, err2)
		}
	}
	return nil
}
