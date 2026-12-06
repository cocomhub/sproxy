// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package sproxy_test

// dav_e2e_test.go —— **真实二进制**的 WebDAV 条件请求端到端（2026-12-04）。
//
// 为什么要有它：上游 `golang.org/x/net/webdav` 的 PUT **不处理** `If-Match`/`If-None-Match`
// （源码 TODO），本仓在 handler 外包了一层条件校验（`pkg/gateway/webdav/webdavcore`）。
// 包内用例直调 handler，绕过了 mux、SproxySig 认证中间件与**装配层**（`davService` 注入的
// MetaPolicy 决定 `getetag` 是否来自内容校验和）——只有真机能验证「PROPFIND 宣称的 ETag
// 与条件请求比对的 ETag 同源」这条承诺。
//
// 覆盖：
//  1. PUT 新文件 ⇒ 2xx；GET 内容一致；
//  2. PROPFIND Depth:0 ⇒ 207 且 `<getetag>` 非空（强 ETag 来自内容校验和）；
//  3. PUT + `If-None-Match: *`（已存在）⇒ **412**；
//  4. PUT + `If-Match: <getetag>` ⇒ 2xx；用**旧** ETag 再写 ⇒ **412**（内容不变）；
//  5. DELETE + 旧 `If-Match` ⇒ **412**（文件仍在）；用新 ETag ⇒ 2xx（随后 GET 404）。

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// davE2EDo 发一次 WebDAV 请求（复用 SproxySig 签名的 client）。
func davE2EDo(t *testing.T, method, url string, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("构造 %s %s: %v", method, url, err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, derr := authedHTTPClient.Do(req)
	if derr != nil {
		t.Fatalf("%s %s: %v", method, url, derr)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// davPropfindETag 取 PROPFIND Depth:0 响应里的 `<getetag>` 值（含引号）。
func davPropfindETag(t *testing.T, url string) string {
	t.Helper()
	resp, body := davE2EDo(t, "PROPFIND", url, "", map[string]string{"Depth": "0"})
	if resp.StatusCode != http.StatusMultiStatus {
		t.Fatalf("PROPFIND => %d, want 207 (body=%q)", resp.StatusCode, body)
	}
	// getetag 可能带命名空间前缀（D:getetag）—— 用宽松匹配取第一个标签体。
	for _, tag := range []string{"<D:getetag>", "<getetag>"} {
		if i := strings.Index(body, tag); i >= 0 {
			rest := body[i+len(tag):]
			closeTag := "</" + strings.TrimPrefix(tag, "<")
			if j := strings.Index(rest, closeTag); j >= 0 {
				return rest[:j]
			}
		}
	}
	t.Fatalf("PROPFIND 响应缺 getetag: %q", body)
	return ""
}

// TestWebDAVE2E_ConditionalWrites 真实二进制上的 WebDAV 条件写/条件删。
func TestWebDAVE2E_ConditionalWrites(t *testing.T) {
	// sproxy:serial: 起真实 sproxy 子进程 + 固定端口，不能与其它 E2E 并发。
	baseURL, _, cleanup := startSPROXYImpl(t, "webdav:\n  enabled: true\n")
	defer cleanup()
	const davURL = "/dav/cond-e2e.txt"
	full := baseURL + davURL

	// ① PUT 新文件。
	resp, body := davE2EDo(t, http.MethodPut, full, "v1", nil)
	if resp.StatusCode/100 != 2 {
		t.Fatalf("PUT => %d, want 2xx (body=%q)", resp.StatusCode, body)
	}
	resp, body = davE2EDo(t, http.MethodGet, full, "", nil)
	if resp.StatusCode != http.StatusOK || body != "v1" {
		t.Fatalf("GET => %d %q, want 200 \"v1\"", resp.StatusCode, body)
	}

	// ② PROPFIND 的 getetag 必须非空（装配层注入了 MetaPolicy ⇒ 强 ETag）。
	etag1 := davPropfindETag(t, full)
	if strings.Trim(etag1, `"`) == "" {
		t.Fatalf("getetag 为空: %q", etag1)
	}

	// ③ 已存在 + If-None-Match:* ⇒ 412（上游 handler 会直接覆盖）。
	resp, body = davE2EDo(t, http.MethodPut, full, "v2-should-not-land", map[string]string{"If-None-Match": "*"})
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("If-None-Match:* 于已存在资源 => %d, want 412 (body=%q)", resp.StatusCode, body)
	}
	if _, got := davE2EDo(t, http.MethodGet, full, "", nil); got != "v1" {
		t.Fatalf("412 不得覆盖内容, got %q", got)
	}

	// ④ If-Match 匹配 ⇒ 成功；随后旧 ETag ⇒ 412（内容保持 v2）。
	resp, body = davE2EDo(t, http.MethodPut, full, "v2", map[string]string{"If-Match": etag1})
	if resp.StatusCode/100 != 2 {
		t.Fatalf("If-Match 匹配的 PUT => %d, want 2xx (body=%q)", resp.StatusCode, body)
	}
	etag2 := davPropfindETag(t, full)
	if etag2 == etag1 {
		t.Fatalf("内容已变，getetag 却未变: %q", etag2)
	}
	resp, body = davE2EDo(t, http.MethodPut, full, "v3-should-not-land", map[string]string{"If-Match": etag1})
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("过期 If-Match 的 PUT => %d, want 412 (body=%q)", resp.StatusCode, body)
	}
	if _, got := davE2EDo(t, http.MethodGet, full, "", nil); got != "v2" {
		t.Fatalf("412 不得覆盖内容, got %q", got)
	}

	// ⑤ 条件删除：旧 ETag ⇒ 412 且文件仍在；新 ETag ⇒ 2xx 且随后 404。
	resp, body = davE2EDo(t, http.MethodDelete, full, "", map[string]string{"If-Match": etag1})
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("过期 If-Match 的 DELETE => %d, want 412 (body=%q)", resp.StatusCode, body)
	}
	if r, _ := davE2EDo(t, http.MethodGet, full, "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("412 后文件必须仍在, got %d", r.StatusCode)
	}
	resp, body = davE2EDo(t, http.MethodDelete, full, "", map[string]string{"If-Match": etag2})
	if resp.StatusCode/100 != 2 {
		t.Fatalf("If-Match 匹配的 DELETE => %d, want 2xx (body=%q)", resp.StatusCode, body)
	}
	if r, _ := davE2EDo(t, http.MethodGet, full, "", nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("删除后 GET 应 404, got %d", r.StatusCode)
	}
}
