// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package downloader

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateURLHost_RejectsPrivateIPs(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	tests := []struct {
		url     string
		wantErr bool
	}{
		// 环回地址：应拒绝
		{"http://127.0.0.1:8080/file", true},
		{"http://[::1]:8080/file", true},
		{"http://localhost:8080/file", true},
		// 私有地址：应拒绝
		{"http://10.0.0.1/file", true},
		{"http://172.16.0.1/file", true},
		{"http://192.168.1.1/file", true},
		// 链路本地地址：应拒绝
		{"http://169.254.1.1/file", true},
		{"http://[fe80::1]:8080/file", true},
		// 未指定地址：应拒绝
		{"http://0.0.0.0:8080/file", true},
		{"http://[::]:8080/file", true},
		// CGNAT 地址：应拒绝
		{"http://100.64.0.1/file", true},
		{"http://100.127.255.254/file", true},
		// 广播地址：应拒绝
		{"http://255.255.255.255/file", true},
		// 保留地址：应拒绝
		{"http://240.0.0.1/file", true},
		// 公网地址：应允许
		{"https://example.com/file.zip", false},
		{"http://93.184.216.34/file", false},
		// 非 HTTP scheme：应拒绝
		{"ftp://example.com/file", true},
		// 空 host：应拒绝
		{"http:///file", true},
		// 无效 URL：应拒绝
		{"not-a-url", true},
	}
	for _, tt := range tests {
		err := ValidateURLHost(tt.url)
		if (err != nil) != tt.wantErr {
			t.Errorf("ValidateURLHost(%q) error=%v, wantErr=%v", tt.url, err, tt.wantErr)
		}
	}
}

func TestValidateURLHost_IPv6Loopback(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	err := ValidateURLHost("http://[::1]:80/path")
	if err == nil {
		t.Error("expected error for IPv6 loopback")
	}
}

func TestValidateURLHost_IPv4MappedIPv6(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	err := ValidateURLHost("http://[::ffff:127.0.0.1]:80/path")
	if err == nil {
		t.Error("expected error for IPv4-mapped IPv6 loopback")
	}
}

func TestValidateURLHost_PublicHostname(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	err := ValidateURLHost("https://example.com/file.zip")
	if err != nil {
		// 该实现会**真的做 DNS 解析**（防解析到内网），故本断言依赖网络/DNS。
		// 此前是 `t.Logf`：不可达时用例静默变绿（看不出「这条断言这一年没跑过」）；
		// 改成 Skipf 让缺失环境在报告里显式可见，而可达时仍然断言「公网域名必须放行」。
		t.Skipf("解析 example.com 失败（本机无 DNS/网络），跳过公网放行断言: %v", err)
	}
}

// TestValidateURLHost_ResolutionFailureFailsClosed 锁定 **DNS 解析失败必须拒绝**
// （fail-closed）：解析不了 ≠ 安全，放行会让 SSRF 校验在 DNS 故障时静默失效。
//
// 用**语法非法**的 host（含空格）触发解析失败：`LookupIPAddr` 立即返回 invalid domain
// name，不依赖网络 ⇒ 该契约在离线 CI 上也确定可测。
func TestValidateURLHost_ResolutionFailureFailsClosed(t *testing.T) {
	t.Parallel()
	err := ValidateURLHost("https://bad host name/x")
	if err == nil {
		t.Fatal("无法解析的 hostname 必须拒绝（fail-closed）")
	}
	if !strings.Contains(err.Error(), "ssrf:") {
		t.Fatalf("错误必须带 ssrf 前缀（可归因），got %v", err)
	}
}

func TestValidateURLHost_InvalidURL(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	err := ValidateURLHost("")
	if err == nil {
		t.Error("expected error for empty URL")
	}
	err = ValidateURLHost("://")
	if err == nil {
		t.Error("expected error for malformed URL")
	}
}

func TestValidateURLHost_ReservedRanges(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// 0.0.0.0/8 范围内的地址
	err := ValidateURLHost("http://0.1.2.3/file")
	if err == nil {
		t.Error("expected error for 0.0.0.0/8 address")
	}
	// 广播地址
	err = ValidateURLHost("http://255.255.255.255:80/file")
	if err == nil {
		t.Error("expected error for broadcast address")
	}
	// CGNAT
	err = ValidateURLHost("http://100.64.0.1:80/file")
	if err == nil {
		t.Error("expected error for CGNAT address")
	}
	// 198.18.0.0/15 benchmark
	err = ValidateURLHost("http://198.18.0.1:80/file")
	if err == nil {
		t.Error("expected error for benchmark address")
	}
	// 240.0.0.0/4 reserved
	err = ValidateURLHost("http://240.0.0.1:80/file")
	if err == nil {
		t.Error("expected error for 240.0.0.0/4 reserved address")
	}
}

func TestSafeCheckRedirect_TooManyRedirects(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	fn := safeCheckRedirect()
	req := httptest.NewRequest("GET", "http://example.com", nil)
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = httptest.NewRequest("GET", "http://example.com", nil)
	}
	err := fn(req, via)
	if err == nil {
		t.Error("expected error after 10 redirects")
	}
}

func TestSafeCheckRedirect_ExternalURLValidates(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	fn := safeCheckRedirect()
	req := httptest.NewRequest("GET", "http://127.0.0.1:8080/evil", nil)
	err := fn(req, nil)
	if err == nil {
		t.Error("expected error for loopback redirect")
	}
}

func TestSafeCheckRedirect_EmptyScheme(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	fn := safeCheckRedirect()
	req := httptest.NewRequest("GET", "/local/path", nil)
	err := fn(req, nil)
	if err == nil {
		t.Error("expected error for redirect with empty scheme")
	}
}
