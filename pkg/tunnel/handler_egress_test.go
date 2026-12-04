// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// withEgressResolverForTest 注入出站解析器（实例级构造注入，不触碰包级全局）。
func withEgressResolverForTest(fn func(ctx context.Context, host string) ([]net.IP, error)) HandlerOption {
	return func(o *handlerOptions) { o.egressResolver = fn }
}

// testAllowLoopback 让既有的「绝对 URL 转发」用例继续访问 httptest 回环后端；
// 生产默认禁止回环（安全默认），此处是显式 opt-in 的测试用法。
var testAllowLoopback = WithEgressAllowCIDRs([]string{"127.0.0.1/32", "::1/128"})

func newTunnelTestClient(t *testing.T, tunnelURL string) *Client {
	t.Helper()
	c, err := NewClient(testHexKey, tunnelURL, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

// TestForwardExternal_DefaultPolicyBlocksLoopback 锁定安全默认：隧道外部转发
// 不能访问服务端回环地址（认证后的 SSRF 面）。
func TestForwardExternal_DefaultPolicyBlocksLoopback(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("internal"))
	}))
	defer backend.Close()

	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("绝对 URL 不应走本地路由")
	})
	ts := httptest.NewServer(withTunnelKey(testKey, NewLocalHandler(nil, local, nil)))
	defer ts.Close()

	client := newTunnelTestClient(t, ts.URL)
	req, _ := http.NewRequest("GET", backend.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("回环目标必须被拒绝（502），got %d", resp.StatusCode)
	}
	if hits.Load() != 0 {
		t.Fatal("内部后端不应收到任何请求（SSRF 未拦截）")
	}
}

// TestForwardExternal_AllowCIDRsOptInForwards 锁定显式白名单可恢复「转发到本机/内网
// 服务」的调试用法（安全默认 + 显式 opt-in，零回归路径）。
func TestForwardExternal_AllowCIDRsOptInForwards(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("external-response"))
	}))
	defer backend.Close()

	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("绝对 URL 不应走本地路由")
	})
	h := NewLocalHandler(nil, local, nil, WithEgressAllowCIDRs([]string{"127.0.0.1/32"}))
	ts := httptest.NewServer(withTunnelKey(testKey, h))
	defer ts.Close()

	client := newTunnelTestClient(t, ts.URL)
	req, _ := http.NewRequest("GET", backend.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("白名单放行后应 200，got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "external-response" {
		t.Fatalf("响应体 = %q", string(body))
	}
}

// TestForwardExternal_RedirectToBlockedHostRejected 锁定重定向逐跳校验：
// 首跳合法、302 指向私网时必须在连接建立阶段被拒（不能只校验原始 URL）。
func TestForwardExternal_RedirectToBlockedHostRejected(t *testing.T) {
	t.Parallel()

	var firstHopHits atomic.Int64
	firstHop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstHopHits.Add(1)
		http.Redirect(w, r, "http://blocked.example:1/", http.StatusFound)
	}))
	defer firstHop.Close()

	resolve := func(_ context.Context, host string) ([]net.IP, error) {
		if host != "blocked.example" {
			t.Errorf("非预期解析主机 %q", host)
		}
		return []net.IP{net.ParseIP("10.0.0.1")}, nil
	}
	h := NewLocalHandler(nil, nil, nil,
		WithEgressAllowCIDRs([]string{"127.0.0.1/32"}),
		withEgressResolverForTest(resolve),
	)
	ts := httptest.NewServer(withTunnelKey(testKey, h))
	defer ts.Close()

	client := newTunnelTestClient(t, ts.URL)
	req, _ := http.NewRequest("GET", firstHop.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("重定向到私网必须被拒绝（502），got %d", resp.StatusCode)
	}
	if firstHopHits.Load() != 1 {
		t.Fatalf("首跳应命中 1 次，got %d", firstHopHits.Load())
	}
}

// TestForwardExternal_RejectsNonHTTPScheme 锁定只允许 http/https 目标。
func TestForwardExternal_RejectsNonHTTPScheme(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(withTunnelKey(testKey, NewLocalHandler(nil, nil, nil)))
	defer ts.Close()

	client := newTunnelTestClient(t, ts.URL)
	req, _ := http.NewRequest("GET", "file:///etc/passwd", nil)
	_, err := client.Do(req)
	if err == nil {
		t.Fatal("非 http(s) scheme 必须拒绝")
	}
	if !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("期望 400 拒绝，got %v", err)
	}
}
