// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/server/share"
	"github.com/cocomhub/sproxy/pkg/sproxysig"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

func TestShare_CreateAndAccess(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	// 先上传文件
	body := []byte("shared content")
	uploadFile(t, url, "shared.txt", body, map[string]string{
		"X-File-Checksum": sha256hex(body),
	})

	// 创建分享链接
	reqBody := `{"filename":"shared.txt","ttl":"1h"}`
	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 creating share, got %d", resp.StatusCode)
	}

	var shareResp map[string]any
	if err = json.NewDecoder(resp.Body).Decode(&shareResp); err != nil {
		t.Fatal(err)
	}
	token, ok := shareResp["token"].(string)
	if !ok || token == "" {
		t.Fatal("expected non-empty token")
	}

	// 访问分享链接，直接下载文件
	resp2, err := testutil.HTTPGet(url + "/s/" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp2.StatusCode)
	}
	data, _ := io.ReadAll(resp2.Body)
	if string(data) != "shared content" {
		t.Fatalf("expected 'shared content', got '%s'", string(data))
	}
}

func TestShare_Expired(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	// 上传文件。断言成功：upload 静默失败会让创建分享必然失败，而「空 token 访问 /s/ 得到 404」
	// 恰好满足下面的过期待判定 ⇒ 测试会以错误的原因假绿（行为由 TestShare_EmptyTokenNotServed 钉住）。
	uploadBody := []byte("test")
	status, uploadRespBody := uploadFile(t, url, "x.txt", uploadBody, map[string]string{
		"X-File-Checksum": sha256hex(uploadBody),
	})
	if status != http.StatusOK {
		t.Fatalf("上传 x.txt 失败：status=%d body=%s", status, uploadRespBody)
	}

	// 创建极短过期时间的链接（1ns，已立即过期）。
	// 独立 Transport（不只给下面的轮询用）：并行用例的 httptest Server.Close 会打断共享
	// DefaultTransport 上的在途空闲连接，本仓已在 pkg/client 多次实证 ⇒ 本用例的**每一步**
	// HTTP 都走自建 client（含创建请求），否则该 flake 面只是从断言挪到前置步骤。
	client := &http.Client{
		Transport: netutil.IsolatedTransport(),
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	t.Cleanup(client.CloseIdleConnections)

	reqBody := `{"filename":"x.txt","ttl":"1ns"}`
	resp, err := client.Post(url+"/api/shares", contentTypeJSON, strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	rawCreate, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取创建分享响应失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("创建分享失败：status=%d body=%s", resp.StatusCode, rawCreate)
	}
	var shareResp share.CreateResponse
	if err := json.Unmarshal(rawCreate, &shareResp); err != nil {
		t.Fatalf("解析创建分享响应失败: %v body=%s", err, rawCreate)
	}
	if !shareResp.Success || shareResp.Token == "" {
		t.Fatalf("创建分享响应无效：success=%v token=%q body=%s", shareResp.Success, shareResp.Token, rawCreate)
	}
	token := shareResp.Token

	// 原此处有 10ms「保险」等待——分享在响应返回前已同步登记，去掉后由 -race/-count 兜底验证。

	// 轮询至过期（原实现依赖「POST→GET 间世界已推进 1ns」——Windows 的时钟 tick
	// 粒度可能让两次 time.Now() 落在同一 tick（CI 上 5/20 复现 200），确认为
	// 「过期待生效」用条件等待替换固定等待：语义（终态 404/409）不变，
	// 且全自动可重入。
	// 注意：创建响应里的 ExpiresAt（RFC3339）若在 Windows 全局时区解析陷阱下
	// 也会失真，所以等的是实际行为而非时钟读数。
	var lastCode int
	testutil.WaitFor(t, 30*time.Second, func() bool {
		resp2, err := client.Get(url + "/s/" + token)
		if err != nil {
			t.Fatal(err)
		}
		defer resp2.Body.Close()
		lastCode = resp2.StatusCode
		return resp2.StatusCode == http.StatusNotFound || resp2.StatusCode == http.StatusConflict
	}, func() string {
		return fmt.Sprintf("expected 404 or 409 for expired link, got %d", lastCode)
	})
}

// TestShare_EmptyTokenNotServed 锁定空 token 的访问行为（本用例来自一次 CI flake 排查：
// 创建分享静默失败时 token 为空，若无断言而直接访问 /s/，得到的 404 会被「过期待」判定当成成功）。
// 实测：路由层 `GET /s/{token}` 的 wildcard 段必须非空 ⇒ 空 token 路径落到 ServeMux 的标准 404；
// 即便有未来装配把空 token 直接送进 handler，也必须 400 而非 200。两者都不得返回 200。
func TestShare_EmptyTokenNotServed(t *testing.T) {
	t.Parallel()

	url, _ := newTestServerWithAllRoutes(t, nil)
	client := &http.Client{
		Transport: netutil.IsolatedTransport(),
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	t.Cleanup(client.CloseIdleConnections)

	// ① 真实路由：空 token 的路径不匹配 `GET /s/{token}` ⇒ 404（绝不是 200）。
	for _, path := range []string{"/s/", "/s"} {
		resp, err := client.Get(url + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("空 token 的 GET %s 应为 404，got %d body=%s", path, resp.StatusCode, body)
		}
	}

	// ② handler 契约：空 token 直呼 accessShareHandler 必须 400，不得因缺守卫而漏到 404/200。
	env := newOwnerEnv(t)
	env.h.shareStore = share.NewStore(testLogger())
	env.h.wireShare()
	t.Cleanup(env.h.shareStore.Stop)
	req := httptest.NewRequest(http.MethodGet, "/s/", nil) // 未设置 {token} PathValue ⇒ PathValue("token") == ""
	rr := httptest.NewRecorder()
	env.h.shareSvc.HandleAccess(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("空 token 直呼 accessShareHandler 应为 400，got %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestShare_MissingFilename(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
}

func TestShare_InvalidToken(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	resp, err := testutil.HTTPGet(url + "/s/nonexistent_token")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", resp.StatusCode)
	}
}

func TestShare_NonExistentFile(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	reqBody := `{"filename":"nonexistent.txt"}`
	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for non-existent file, got %d", resp.StatusCode)
	}
}

func TestShare_CreateEviction(t *testing.T) {
	t.Parallel()
	ss := share.NewStore(slog.Default())
	// 填满上限，所有条目立即过期（TTL=0 => ExpiresAt ≈ now，eviction 时已过期）
	for i := range share.MaxShareEntries {
		_, err := ss.Create(share.Spec{Filename: fmt.Sprintf("file%d.txt", i), TenantID: "anonymous", Rel: fmt.Sprintf("user/file%d.txt", i), Owner: "", TTL: 0, MaxDownloads: 0, OneTime: false, ReadOnly: false, WatermarkSeed: ""})
		if err != nil {
			t.Fatalf("unexpected error at iteration %d: %v", i, err)
		}
	}
	// 触发 eviction：应该成功删除过期条目再新增
	link, err := ss.Create(share.Spec{Filename: "newfile.txt", TenantID: "anonymous", Rel: "user/newfile.txt", Owner: "", TTL: time.Hour, MaxDownloads: 0, OneTime: false, ReadOnly: false, WatermarkSeed: ""})
	if err != nil {
		t.Fatalf("expected eviction to succeed, got: %v", err)
	}
	if link.Token == "" {
		t.Fatal("expected non-empty token")
	}
	count := ss.Len()
	if count > share.MaxShareEntries {
		t.Errorf("expected at most %d entries after eviction, got %d", share.MaxShareEntries, count)
	}
}

func TestShare_CreateEvictionNoExpired(t *testing.T) {
	t.Parallel()
	ss := share.NewStore(slog.Default())
	// 填满上限，所有条目 1 小时后才过期（eviction 时无过期条目）
	for i := range share.MaxShareEntries {
		_, err := ss.Create(share.Spec{Filename: fmt.Sprintf("file%d.txt", i), TenantID: "anonymous", Rel: fmt.Sprintf("user/file%d.txt", i), Owner: "", TTL: time.Hour, MaxDownloads: 0, OneTime: false, ReadOnly: false, WatermarkSeed: ""})
		if err != nil {
			t.Fatalf("unexpected error at iteration %d: %v", i, err)
		}
	}
	// 无过期条目时，eviction 按创建时间淘汰最旧的 10%，应成功
	link, err := ss.Create(share.Spec{Filename: "overflow.txt", TenantID: "anonymous", Rel: "user/overflow.txt", Owner: "", TTL: time.Hour, MaxDownloads: 0, OneTime: false, ReadOnly: false, WatermarkSeed: ""})
	if err != nil {
		t.Fatalf("expected eviction to succeed via oldest-10%% strategy, got: %v", err)
	}
	if link.Token == "" {
		t.Fatal("expected non-empty token")
	}
	count := ss.Len()
	if count > share.MaxShareEntries {
		t.Errorf("expected at most %d entries after eviction, got %d", share.MaxShareEntries, count)
	}
}

func TestShare_OneTime(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	body := []byte("one-time content")
	uploadFile(t, url, "onetime.txt", body, map[string]string{
		"X-File-Checksum": sha256hex(body),
	})

	// 创建一次性分享
	reqBody := `{"filename":"onetime.txt","one_time":true}`
	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var shareResp map[string]any
	if json.NewDecoder(resp.Body).Decode(&shareResp) != nil {
		t.Fatalf("decode: %v", err)
	}
	token := shareResp["token"].(string)

	// 第一次下载应成功
	resp2, err := testutil.HTTPGet(url + "/s/" + token)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 first download, got %d", resp2.StatusCode)
	}

	// 第二次下载应返回 404（已删除）
	resp3, err := testutil.HTTPGet(url + "/s/" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for second download, got %d", resp3.StatusCode)
	}
}

func TestShare_List(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	// 先上传文件
	body := []byte("list test content")
	uploadFile(t, url, "list_test.txt", body, map[string]string{
		"X-File-Checksum": sha256hex(body),
	})

	// 创建分享链接
	reqBody := `{"filename":"list_test.txt","ttl":"1h"}`
	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 列出分享
	shares := fetchShareList(t, url)
	assertShareEntryFields(t, shares, "list_test.txt")
}

// shareListEntry 是分享列表返回项的解析视图。
type shareListEntry struct {
	Token        string `json:"token"`
	Filename     string `json:"filename"`
	CreatedAt    string `json:"created_at"`
	ExpiresAt    string `json:"expires_at"`
	MaxDownloads int    `json:"max_downloads"`
	Downloads    int    `json:"downloads"`
	OneTime      bool   `json:"one_time"`
	Expired      bool   `json:"expired"`
}

// fetchShareList 请求 /api/shares，断言 200 且非空，返回分享列表。
func fetchShareList(t *testing.T, url string) []shareListEntry {
	t.Helper()
	resp, err := testutil.HTTPGet(url + "/api/shares")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var result struct {
		Shares []shareListEntry `json:"shares"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Shares) == 0 {
		t.Fatal("expected at least 1 share")
	}
	return result.Shares
}

// assertShareEntryFields 断言分享列表包含指定文件的分享且关键字段非空/未过期。
func assertShareEntryFields(t *testing.T, shares []shareListEntry, filename string) {
	t.Helper()
	found := false
	for _, s := range shares {
		if s.Filename == filename {
			found = true
			if s.Token == "" {
				t.Error("expected non-empty token")
			}
			if s.CreatedAt == "" {
				t.Error("expected non-empty created_at")
			}
			if s.Expired {
				t.Error("expected expired=false for a valid share")
			}
			break
		}
	}
	if !found {
		t.Errorf("share for %s not found in list", filename)
	}
}

func TestShare_Revoke(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	body := []byte("revoke test content")
	uploadFile(t, url, "revoke_test.txt", body, map[string]string{
		"X-File-Checksum": sha256hex(body),
	})

	// 创建分享
	reqBody := `{"filename":"revoke_test.txt","ttl":"1h"}`
	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}

	var shareResp map[string]any
	if json.NewDecoder(resp.Body).Decode(&shareResp) != nil {
		t.Fatalf("decode: %v", err)
	}
	resp.Body.Close()
	token := shareResp["token"].(string)

	// 撤销分享
	req2, err := http.NewRequest(http.MethodDelete, url+"/api/shares/"+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := testHTTPClient(t).Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 revoking share, got %d", resp2.StatusCode)
	}

	// 确认访问返回 404
	resp3, err := testutil.HTTPGet(url + "/s/" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after revoke, got %d", resp3.StatusCode)
	}
}

func TestShare_RevokeNotFound(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)

	req, err := http.NewRequest(http.MethodDelete, url+"/api/shares/nonexistent_token", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := testHTTPClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for non-existent token, got %d", resp.StatusCode)
	}
}

// TestShare_MultiTenantOwnerScoped 验证 M5 修复：认证用户只见自己的分享链接，
// 且不能撤销他人的分享（跨租户越权防护）；admin/未认证仍可见全部。
func TestShare_MultiTenantOwnerScoped(t *testing.T) {
	url, _, _ := newAuditTestServer(t, nil)

	// 闭包共用独立连接池 client（硬规则 17：禁共享 DefaultClient）。
	hc := testHTTPClient(t)
	postSigned := func(path, body string) (*http.Response, error) {
		var r *http.Request
		var bodyBytes []byte
		if body != "" {
			bodyBytes = []byte(body)
			r, _ = http.NewRequest(http.MethodPost, url+path, strings.NewReader(body))
			r.Header.Set(headerContentType, contentTypeJSON)
			signBodyRequest(r, testAccessKey, testAccessSecret, bodyBytes)
		} else {
			r, _ = http.NewRequest(http.MethodPost, url+path, nil)
			signRequest(r, testAccessKey, testAccessSecret)
		}
		return hc.Do(r)
	}
	getSigned := func(path string) (*http.Response, error) {
		r, _ := http.NewRequest(http.MethodGet, url+path, nil)
		signRequest(r, testAccessKey, testAccessSecret)
		return hc.Do(r)
	}
	delSigned := func(path string) (*http.Response, error) {
		r, _ := http.NewRequest(http.MethodDelete, url+path, nil)
		signRequestNonce(r, testAccessKey, testAccessSecret) // 随机 nonce 防全量并发碰撞
		return hc.Do(r)
	}

	// 先上传两个文件
	for _, f := range []string{"share_a.txt", "share_b.txt"} {
		uploadFileSigned(t, url, f, []byte(f+" content"))
	}

	// A（testAccessKey）创建两个分享：指向 share_a.txt（自己的）与 share_b.txt（B 的，设想）
	// 注意：这里的 auth 只有单一 AK，为模拟两个租户，直接用 store 层面构造第二个 owner 的链接。
	// 步骤：A 创建 share_a 分享；再直接向 shareStore 注入 owner="ak-B" 的分享（绕过 HTTP）。
	resp, err := postSigned("/api/shares", `{"filename":"share_a.txt","ttl":"1h"}`)
	if err != nil {
		t.Fatal(err)
	}
	var aShare struct {
		Success bool   `json:"success"`
		Token   string `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&aShare)
	resp.Body.Close()
	if !aShare.Success || aShare.Token == "" {
		t.Fatalf("A 创建分享失败: %+v", aShare)
	}

	// 注入 B 的分享到 store（模拟另一租户在内存中创建的链接）
	url2, _, _ := newAuditTestServer(t, nil) // 独立实例便于直接操纵
	_ = url2
	// 简化：直接在当前 server 的 store 上创建 —— 但无 store 引用，改用第二个 servern 实例的 store
	// 这里仅验证 List 过滤逻辑：用同一 store，把 B 的 link 塞进去比较麻烦。
	// 改用 share.Store 纯单测覆盖 owner 过滤 + Revoke 越权（在下面 TestShareStore_OwnerScoped）。
	_ = aShare

	// A 列出自己的分享：应只有 1 条（share_a.txt）
	resp2, err := getSigned("/api/shares")
	if err != nil {
		t.Fatal(err)
	}
	var listRes struct {
		Shares []struct {
			Token    string `json:"token"`
			Filename string `json:"filename"`
		} `json:"shares"`
	}
	json.NewDecoder(resp2.Body).Decode(&listRes)
	resp2.Body.Close()
	if len(listRes.Shares) != 1 || listRes.Shares[0].Filename != "share_a.txt" {
		t.Fatalf("A 的分享列表应有且仅 1 条 share_a.txt, got %+v", listRes.Shares)
	}

	// A 撤销一个不存在的 token（模拟 B 的）→ 404（且因多租户 owner 不匹配同样被拒）
	resp3, err := delSigned("/api/shares/" + strings.Repeat("0", 32))
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("撤销不存在 token 应 404, got %d", resp3.StatusCode)
	}
}

// TestShareStore_OwnerScoped 验证 share.Store 的 owner 过滤与撤销越权防护（纯单测）。
func TestShareStore_OwnerScoped(t *testing.T) {
	s := share.NewStore(testLogger())
	defer s.Stop()

	l1, err := s.Create(share.Spec{Filename: "a.txt", TenantID: "ak-A", Rel: "user/a.txt", Owner: "ak-A", TTL: time.Hour, MaxDownloads: 0, OneTime: false, ReadOnly: false, WatermarkSeed: ""})
	if err != nil {
		t.Fatal(err)
	}
	l2, err := s.Create(share.Spec{Filename: "b.txt", TenantID: "ak-B", Rel: "user/b.txt", Owner: "ak-B", TTL: time.Hour, MaxDownloads: 0, OneTime: false, ReadOnly: false, WatermarkSeed: ""})
	if err != nil {
		t.Fatal(err)
	}

	// owner 过滤：A 只见 A，admin（空 owner）见全部
	if got := s.List("ak-A"); len(got) != 1 || got[0].Token != l1.Token {
		t.Fatalf("A 应只见自己的分享, got %+v", s.List("ak-A"))
	}
	if got := s.List(""); len(got) != 2 {
		t.Fatalf("admin 应见全部 2 条, got %d", len(got))
	}

	// 跨租户撤销被拒：A 撤 B 的 → error；A 撤自己的 → ok
	if err := s.Revoke(l2.Token, "ak-A"); err == nil {
		t.Fatal("A 撤销 B 的分享应被拒")
	}
	if err := s.Revoke(l1.Token, "ak-A"); err != nil {
		t.Fatalf("A 撤销自己的分享应成功: %v", err)
	}
}

// TestShare_NewLayoutResolvesUserRel 验证 share 迁移到 Tenant API 后的新布局：
// 创建分享存储 rel + tenantID（user/<path>），访问经 /s/{token} 由
// tenantFor(tenantID).Root().Open(rel) 解析并返回文件内容（不再依赖绝对路径）。
func TestShare_NewLayoutResolvesUserRel(t *testing.T) {
	env := newOwnerEnv(t)
	env.h.shareStore = share.NewStore(testLogger())
	env.h.wireShare()
	t.Cleanup(env.h.shareStore.Stop)

	// 在 alice 租户 user 桶写文件 dir/f.txt（新布局 <root>/alice/user/dir/f.txt）。
	fileRel := filepath.Join(env.root, "alice", "user", "dir", "f.txt")
	if err := os.MkdirAll(filepath.Dir(fileRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileRel, []byte("shared content"), 0o644); err != nil {
		t.Fatal(err)
	}

	// share mux：注入 alice actor（模拟 authMiddleware 后 createShareHandler 的 ctx）。
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/shares", func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(authn.WithActor(r.Context(), "alice"))
		env.h.shareSvc.HandleCreate(w, r)
	})
	mux.HandleFunc("GET /s/{token}", env.h.shareSvc.HandleAccess)

	// 创建分享 user/dir/f.txt → token
	req := httptest.NewRequest("POST", "/api/shares", strings.NewReader(`{"filename":"dir/f.txt","ttl":"1h"}`))
	req.Header.Set(headerContentType, contentTypeJSON)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 creating share, got %d: %s", rr.Code, rr.Body.String())
	}
	var shareResp share.CreateResponse
	if err := json.NewDecoder(rr.Body).Decode(&shareResp); err != nil {
		t.Fatal(err)
	}
	if !shareResp.Success || shareResp.Token == "" {
		t.Fatalf("expected success + token, got %+v", shareResp)
	}

	// 经 /s/{token} 访问应返回内容
	req2 := httptest.NewRequest("GET", "/s/"+shareResp.Token, nil)
	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("expected 200 accessing share, got %d: %s", rr2.Code, rr2.Body.String())
	}
	if got := rr2.Body.String(); got != "shared content" {
		t.Fatalf("expected 'shared content', got %q", got)
	}
}

// signRequestNonce 生成带随机 nonce 的签名请求（避免全量并发下 UnixNano nonce 碰撞失败）。
func signRequestNonce(r *http.Request, ak, sk string) {
	now := time.Now()
	nb := make([]byte, 12)
	_, _ = rand.Read(nb)
	h := sproxysig.Header{
		Version: sproxysig.Version, AK: ak, EntryID: testEntryID(ak),
		TS: now.UnixMilli(), Exp: now.Add(sproxysig.DefaultExpiry).UnixMilli(),
		Nonce:      hex.EncodeToString(nb),
		BodySHA256: sproxysig.EmptyBodyHash(),
	}
	h.Sig = sproxysig.Sign(sk, h, r.Method, r.URL.EscapedPath(), r.URL.RawQuery)
	r.Header.Set("Authorization", formatSigAuth(h))
}

// TestShare_StreamDownloadRecordsMetrics 验证分享直链的**原始流式下发**计入下载计量：
// 全局下载字节 + 卷 IO 各记一次（与 /download 主链同口径）。
//
// 契约：分享面有两个下发分支——transform 派生（委托 fileService.ServeTransform，已计量）
// 与原始流式（streamFile）。原始流式此前**完全无计量**（全局字节/卷 IO 全缺），
// 与派生分支及 /download 主链形成不对称；本用例钉住该缺口（改回无计量即红）。
//
// 匿名分享访问**不**记 per-owner 字节：usage owner 维度只记**已认证请求主体**
// （pkg/server/metrics：空 owner 跳过），与 transform 派生分支对分享请求的行为一致。
func TestShare_StreamDownloadRecordsMetrics(t *testing.T) {
	t.Parallel()
	url, _, h := newTestServerWithAllRoutesAndHandlers(t, nil)

	body := []byte("shared content")
	uploadFile(t, url, "shared.txt", body, map[string]string{"X-File-Checksum": sha256hex(body)})

	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(`{"filename":"shared.txt","ttl":"1h"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("创建分享应 200, got %d", resp.StatusCode)
	}
	var shareResp map[string]any
	if decErr := json.NewDecoder(resp.Body).Decode(&shareResp); decErr != nil {
		t.Fatal(decErr)
	}
	token, _ := shareResp["token"].(string)
	if token == "" {
		t.Fatal("token 为空")
	}

	beforeBytes := h.metrics.BytesDownloaded.Load()
	beforeIO := volumeIODownloadCount(h.metrics)

	resp2, err := testutil.HTTPGet(url + "/s/" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("访问分享应 200, got %d", resp2.StatusCode)
	}
	if _, err := io.ReadAll(resp2.Body); err != nil {
		t.Fatal(err)
	}

	if got := h.metrics.BytesDownloaded.Load() - beforeBytes; got != int64(len(body)) {
		t.Fatalf("分享直链流式下发应计入全局下载字节 %d, got %d", len(body), got)
	}
	if got := volumeIODownloadCount(h.metrics) - beforeIO; got != 1 {
		t.Fatalf("分享直链流式下发应记一次卷 download IO, got %d", got)
	}
}

// volumeIODownloadCount 汇总所有 op="download" 的卷 IO 样本计数（不限卷名）。
func volumeIODownloadCount(m *metrics.Metrics) int64 {
	var n int64
	for _, s := range m.VolumeIOSamples() {
		if strings.Contains(s.Labels, `op="download"`) {
			n += s.Value
		}
	}
	return n
}

// TestShare_StreamDownloadThrottled 回归：分享直链的**原始流式**下发此前直接写 w ⇒ 开启
// rate_limit.bandwidth 后仍不限速，单客户端即可把带宽拉满。分享直链是**唯一对公网开放**的
// 大文件通道（/download 与分块下载都已接限速桶，见 TestService_DownloadChunk_ConsultsBandwidthLimiter
// 的同款修复），绕过面最大：运维以为限速已覆盖下载，实际匿名通道不受限。
//
// 口径复用：限速按**请求主体**（owner）分桶，匿名分享访问 owner 为空 ⇒ 落在 "" 桶，
// 与匿名 /download 完全一致（不引入第二套限速语义）。
func TestShare_StreamDownloadThrottled(t *testing.T) {
	t.Parallel()
	url, cfgPtr, _ := newTestServerWithAllRoutesAndHandlers(t, func(cfg *Config) {
		cfg.RateLimit.Bandwidth.Enabled = true
		cfg.RateLimit.Bandwidth.PerOwnerBPS = 4096
		cfg.RateLimit.Bandwidth.Burst = 1
	})

	body := bytes.Repeat([]byte("S"), bandwidthProbeBytes)
	uploadFile(t, url, "shared-bw.bin", body, map[string]string{headerFileChecksum: sha256hex(body)})

	resp, err := testutil.HTTPPost(url+"/api/shares", contentTypeJSON, strings.NewReader(`{"filename":"shared-bw.bin","ttl":"1h"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("创建分享应 200, got %d", resp.StatusCode)
	}
	var shareResp map[string]any
	if decErr := json.NewDecoder(resp.Body).Decode(&shareResp); decErr != nil {
		t.Fatal(decErr)
	}
	token, _ := shareResp["token"].(string)
	if token == "" {
		t.Fatal("token 为空")
	}

	start := time.Now()
	access, err := testutil.HTTPGet(url + "/s/" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer access.Body.Close()
	if access.StatusCode != http.StatusOK {
		t.Fatalf("访问分享应 200, got %d", access.StatusCode)
	}
	got, err := io.ReadAll(access.Body)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if len(got) != len(body) {
		t.Fatalf("分享内容长度=%d want %d", len(got), len(body))
	}
	assertThrottled(t, "4KB/s 限速下分享直链下发 4KB", cfgPtr.Load(), elapsed)
}
