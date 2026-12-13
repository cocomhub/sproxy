// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// helpers_e2e_test.go 收录 PR-F2 交互式 Web UI E2E 的全部共享 helper（服务启动、
// 定位/文本等待、dialog 处理、请求体解析、本地文件源、审计 seed、TOTP 算码、签名请求
// 记录等）——各 helper 的职责与用法见其函数注释。helper 随使用它的任务增量引入（避免
// 尚未被引用的包级函数触发 lint `unused`）。
//
// 无凭据前提与既有 testServer 完全一致（CredentialTTL=-1 → ring 空 +
// AllowInsecureLoopback=true → loopback 兜底放行），保证既有用例语义不变。

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// waitLoc 用 locator-based 等待替代已废弃的 Page.WaitForSelector（strict=false：
// First() 取首个，等价旧 Page.WaitForSelector 的多匹配语义）。state 传 nil 表示
// Playwright 默认（visible）。
// expandCompletedGroup 展开「已完成」分组（`#transfer-body summary`）并等待它出现。
//
// 为什么要这个 helper（2026-12-04 修 flake）：调用点此前是
//
//	page.Evaluate(`_cloudTasks.push(...); switchTransferChannel('cloud_tasks')`)
//	page.Locator("#transfer-body summary").First().Click()
//
// —— 注入后立刻点。若此刻**还有在途的 refreshCloudTasks** 把 `_cloudTasks` 覆盖回服务端
// 空列表，或渲染尚未落到 DOM，`summary` 就永远不出现，Click 以 30s 超时失败
// （CI 实测：TestCloudDownloadUnverifiedBadge 偶发 30s timeout，重跑即过）。
//
// 先**同步**调用 `renderTransferChannel()`（按当前内存数组重建 DOM，无网络），再等元素出现，
// 把「注入 → 渲染 → 点击」三步的顺序固定下来。
// stopCloudPollingAndWaitIdle 停掉 3s 轮询并等待在途请求落回（注入假数据前的**必要前置**）。
//
// 顺序必须是「先停轮询、再等归零」：
//   - 若反过来（先等归零、再停轮询），两步之间隔着两次 Evaluate 往返（毫秒级），
//     3s 的 tick 可能正好落在窗口里 ⇒ 新一轮 `refreshCloudTasks` 在途，
//     它的 `.then` 会把 `_cloudTasks` 覆盖成服务端结果 ⇒ 注入的假任务被抹掉
//     （实测 CI flake：`等待已完成分组 summary: … (transfer-body="暂无传输记录")`）。
//   - 停掉轮询后就不会再有新请求，只需等最后一个在途请求结束。
func stopCloudPollingAndWaitIdle(t *testing.T, page playwright.Page) {
	t.Helper()
	if _, err := page.Evaluate(`(() => { stopCloudPolling(); return true; })()`); err != nil {
		t.Fatalf("stopCloudPolling: %v", err)
	}
	// **必须用裸标识符而不是 `window.` 前缀**（2026-12-13 修 CI flake）：
	// `app.js` 里 `_cloudTasksInFlight` 是顶层 `let`（词法绑定，**不在 window 上**）⇒
	// `window._cloudTasksInFlight` 恒为 undefined ⇒ 该等待**立即返回 true**，等于从未生效；
	// 于是「注入后又被在途 refreshCloudTasks 覆盖」的竞态照旧发生（CI 上表现为
	// `TestCloudDownloadIntegrityBadge` 等用例 30s 超时、body 仍是空态）。
	const waitIdle = `(() => {
	  const deadline = Date.now() + 5000;
	  const tasksBusy = () => (typeof _cloudTasksInFlight !== 'undefined') ? _cloudTasksInFlight : false;
	  const groupsBusy = () => (typeof _cloudGroupsInFlight !== 'undefined') ? _cloudGroupsInFlight : false;
	  return new Promise((resolve) => {
	    const tick = () => {
	      if (!tasksBusy() && !groupsBusy()) { resolve(true); return; }
	      if (Date.now() > deadline) { resolve(false); return; }
	      setTimeout(tick, 50);
	    };
	    tick();
	  });
	})()`
	if v, err := page.Evaluate(waitIdle); err != nil || v != true {
		t.Fatalf("等待云任务/组在途请求归零失败: v=%v err=%v", v, err)
	}
}

func expandCompletedGroup(t *testing.T, page playwright.Page) {
	t.Helper()
	if _, err := page.Evaluate(`(() => { if (typeof renderTransferChannel === 'function') { renderTransferChannel(); } return true; })()`); err != nil {
		t.Fatalf("重渲染传输频道: %v", err)
	}
	const summarySel = "#transfer-body summary"
	// 与 waitTextVisible 同口径：窗口下限 30s（CI 慢机 8s 不够，实测 flake）。
	if err := waitLoc(page, summarySel, playwright.WaitForSelectorStateVisible, 30000); err != nil {
		body, _ := page.Locator("#transfer-body").TextContent()
		t.Fatalf("等待已完成分组 summary: %v (transfer-body=%q)", err, body)
	}
	if err := page.Locator(summarySel).First().Click(); err != nil {
		t.Fatalf("展开已完成分组: %v", err)
	}
}

// waitLoc 等待 selector 进入指定状态。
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

// acceptDialog 对每个 dialog 一律 Accept（prompt 时写入 promptText）。
func acceptDialog(page playwright.Page, promptText string) {
	respondDialogs(page, func(d playwright.Dialog) { _ = d.Accept(promptText) })
}

// requestJSON 解析捕获到的请求体 JSON 到 v。
func requestJSON(t *testing.T, req playwright.Request, v any) {
	t.Helper()
	b, err := req.PostDataBuffer()
	if err != nil {
		t.Fatalf("读取请求体: %v", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("解析请求体 JSON: %v (body=%q)", err, string(b))
	}
}

// signedRequestRecorder 记录页面发出的带 SproxySig v=2 签名头的外发请求。
//
// 判据用「任一带签名外发请求」而非固定 GET /api/files：一旦凭据生效，前端
// effectiveMode() 可能切到隧道模式（POST /tunnel，内层请求被加密不可见），此时签名头
// 挂在外层 /tunnel 上；无凭据/服务端关闭隧道时则是直连 GET /api/files。两者都是
// 「凭据已参与请求签名」的等价证据。
type signedRequestRecorder struct {
	mu   sync.Mutex
	urls []string
}

// recordSignedRequests 在 page 上安装常驻请求监听，返回记录器（须在触发动作前安装）。
func recordSignedRequests(page playwright.Page) *signedRequestRecorder {
	r := &signedRequestRecorder{}
	page.OnRequest(func(req playwright.Request) {
		if strings.HasPrefix(req.Headers()["authorization"], "SproxySig v=2 ") {
			r.mu.Lock()
			r.urls = append(r.urls, req.Method()+" "+req.URL())
			r.mu.Unlock()
		}
	})
	return r
}

// count 返回当前已记录的签名请求数。
func (r *signedRequestRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.urls)
}

// waitIncrease 轮询直到签名请求数超过 baseline（≤timeout），返回最新一条描述；
// 超时返回空串。
func (r *signedRequestRecorder) waitIncrease(baseline int, timeoutMs float64) string {
	// 非致命轮询（超时返回 ""，由调用方决定语义）
	var last string
	if !testutil.WaitForBool(e2eWindow(timeoutMs), func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.urls) > baseline {
			last = r.urls[len(r.urls)-1]
			return true
		}
		return false
	}) {
		return ""
	}
	return last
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

// startFileSource 启动一个 127.0.0.1 的 httptest 文件源，返回可见 URL 与 cleanup。
// 用于云下载 e2e（cloud_download_allow_private=true 才放行回环源）。
func startFileSource(t *testing.T, name string, content []byte) (string, func()) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		_, _ = w.Write(content)
	})
	ts := httptest.NewServer(mux) // 默认 127.0.0.1
	return ts.URL + "/" + name, ts.Close
}

// startStallingSource 启动一个「挂住不返回」的源：handler 阻塞到 stop() 被调用，
// 使云任务停在 downloading 状态，供取消（cancel）用例断言。
func startStallingSource(t *testing.T, name string) (string, func()) {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
		<-done // 直到 cleanup 才解除阻塞
	})
	ts := httptest.NewServer(mux)
	return ts.URL + "/" + name, func() { once.Do(func() { close(done) }); ts.Close() }
}

// seedConfigUpdate 用真实 HTTP PUT /api/config 触发一条 config_update 审计事件
// （config_api.go 无条件 RecordAudit）。返回状态码。loopback + 无凭据兜底放行。
func seedConfigUpdate(t *testing.T, baseURL string) int {
	t.Helper()
	body := strings.NewReader(`{"log_level":"info"}`)
	req, err := http.NewRequest(http.MethodPut, baseURL+"/api/config", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("seed config update: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// waitToastSuccess 轮询 #toast 文本包含 want（≤timeoutMs），并断言其样式类含
// toast-success——证明前端走的是成功分支（而非「服务端成功却弹错误 toast」）。
// showToast 3s 后仅移除 show 类（opacity），textContent/class 保留，断言稳定。
func waitToastSuccess(t *testing.T, page playwright.Page, want string, timeoutMs float64) {
	t.Helper()
	waitTextVisible(t, page, "#toast", want, timeoutMs)
	cls, err := page.Locator("#toast").GetAttribute("class")
	if err != nil {
		t.Fatalf("读取 #toast class: %v", err)
	}
	if !strings.Contains(cls, "toast-success") {
		t.Fatalf("#toast class = %q, want 含 toast-success（成功分支未生效）", cls)
	}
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

// waitTextGone 轮询 sel 容器的 InnerText，直到不再包含 want（≤timeout）。
// 用于断言删除/重命名/切目录后的行消失（避免只断元素存在）。
func waitTextGone(t *testing.T, page playwright.Page, sel, want string, timeoutMs float64) {
	t.Helper()
	testutil.WaitFor(t, e2eWindow(timeoutMs), func() bool {
		txt, err := page.Locator(sel).InnerText()
		return err == nil && !strings.Contains(txt, want)
	}, "文本应消失")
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

// testServerAdmin 与 testServer 相同，但无认证回环兜底的 Principal 角色为 **admin**。
// 用途：审计读面是 admin-only（M1-11），审计面板类 e2e（导出/筛选）必须以管理员身份跑，
// 否则 GET /api/audit 返回 403、面板不渲染（这正是 M1-11 后既有 UI e2e 变红的原因）。
func testServerAdmin(t *testing.T) (string, *server.Config, func()) {
	t.Helper()
	url, _, cfg, cleanup := testServerCfgWithHandlers(t, nil, func(o *server.RegisterRoutesOpts) {
		o.InsecureLoopbackRole = "admin"
	})
	return url, cfg, cleanup
}

// seedUploadWithMeta 上传带 X-File-Meta-Extra 头的文件（与 seedUploadMultipart 同路径，
// 仅多一个 meta 头；raw JSON 即可，服务端 parseMetaExtraHeader 两解 base64/raw）。
func seedUploadWithMeta(t *testing.T, baseURL, filename string, content []byte, metaJSON string) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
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
	if metaJSON != "" {
		req.Header.Set("X-File-Meta-Extra", metaJSON)
	}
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

// consoleSectionClick 通过**真实用户入口**切控制台分区：点「分区 ▾」→ 在浮层里点目标分区。
//
// 背景（2026-12-03 交互重构）：分区栏由「190px 常驻左栏」改为**默认收起的浮层**，
// 直接 `Locator("[data-cs=x]").Click()` 会因元素不可见而超时。所有用例都必须走这条真实
// 路径（而不是 JS `.click()` 绕过可见性）——否则「面板打不开」这类缺陷不会被任何用例发现。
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
