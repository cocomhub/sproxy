// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_url_test.go 钉住远端源的安全与正确性（2026-12-05）：
//   - 默认禁用（允许清单为空）；
//   - 只跑 https（http/其他 scheme 一律拒）；
//   - 必须命中允许清单；
//   - **只走区间读取**（不支持 206 ⇒ 拒绝，不静默整文件下载）；
//   - 远端长度与 meta 不一致 ⇒ 拒绝（防用错源写出错数据）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// timeZero 是 ServeContent 的固定 modtime（避免 Last-Modified 干扰断言）。
var timeZero = time.Unix(0, 0)

// TestValidateRemoteSource_Defaults 安全默认清单。
func TestValidateRemoteSource_Defaults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		url     string
		allow   []string
		wantErr string
	}{
		{"空清单禁用", "https://example.com/f.bin", nil, "未配置远端源允许主机"},
		{"非 https 拒绝", "http://example.com/f.bin", []string{"example.com"}, "必须是 https"},
		{"主机不在清单", "https://evil.example/f.bin", []string{"example.com"}, "不在允许清单"},
		{"命中清单", "https://example.com/f.bin", []string{"example.com"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := validateRemoteSource(c.url, c.allow)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("应通过：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("应报 %q，实际 %v", c.wantErr, err)
			}
		})
	}
}

// TestHTTPRangeSource_ReadsExactRanges 区间读取逐字节正确，且不越界。
func TestHTTPRangeSource_ReadsExactRanges(t *testing.T) {
	t.Parallel()
	payload := []byte("0123456789abcdefghij")
	var gotRanges []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRanges = append(gotRanges, r.Header.Get("Range"))
		http.ServeContent(w, r, "f.bin", timeZero, strings.NewReader(string(payload)))
	}))
	t.Cleanup(srv.Close)
	src := &httpRangeSource{client: srv.Client(), url: srv.URL + "/f.bin", size: int64(len(payload))}
	buf := make([]byte, 4)
	if _, err := src.ReadAt(context.Background(), buf, 5); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if string(buf) != "5678" {
		t.Fatalf("读取错误：%q", buf)
	}
	if len(gotRanges) != 1 || !strings.HasPrefix(gotRanges[0], "bytes=5-8") {
		t.Fatalf("必须用单区间 Range 读取，实际 %v", gotRanges)
	}
	if _, err := src.ReadAt(context.Background(), make([]byte, 4), int64(len(payload))-1); err == nil {
		t.Fatal("越界读必须报错（不得静默返回短数据）")
	}
}

// TestProbeRemoteSize_RequiresPartialContent 远端不支持 Range ⇒ 明确拒绝。
func TestProbeRemoteSize_RequiresPartialContent(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK) // 忽略 Range
		_, _ = w.Write([]byte("full-body"))
	}))
	t.Cleanup(srv.Close)
	if _, err := probeRemoteSize(context.Background(), srv.Client(), srv.URL); err == nil ||
		!strings.Contains(err.Error(), "不支持区间读取") {
		t.Fatalf("应拒绝不支持 Range 的源：%v", err)
	}
}

// TestProbeRemoteSize_ParsesTotal probe 能解析 Content-Range 总长度。
func TestProbeRemoteSize_ParsesTotal(t *testing.T) {
	t.Parallel()
	payload := strings.Repeat("x", 1234)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.bin", timeZero, strings.NewReader(payload))
	}))
	t.Cleanup(srv.Close)
	n, err := probeRemoteSize(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if n != 1234 {
		t.Fatalf("总长度应为 1234，实际 %d", n)
	}
}
