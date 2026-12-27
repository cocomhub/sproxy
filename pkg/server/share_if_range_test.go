// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestShare_LastModifiedAndIfRange 锁定分享响应的 Last-Modified 与 If-Range 语义（RFC 7233）：
// 校验器匹配时才给 206；If-Range 不匹配（旧日期/未知 ETag）必须忽略 Range 回 200 全量，
// 不得静默返回 206 分段（断点续传会拼错内容）。
func TestShare_LastModifiedAndIfRange(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)
	body := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	status, respBody := uploadFile(t, url, "ifrange.txt", body, map[string]string{"X-File-Checksum": sha256hex(body)})
	if status != http.StatusOK {
		t.Fatalf("上传失败 status=%d body=%s", status, respBody)
	}
	client := &http.Client{Transport: netutil.IsolatedTransport()}
	t.Cleanup(client.CloseIdleConnections)

	req, err := http.NewRequest(http.MethodPost, url+"/api/shares", strings.NewReader(`{"filename":"ifrange.txt","ttl":"1h"}`))
	if err != nil {
		t.Fatalf("构造创建分享请求失败: %v", err)
	}
	req.Header.Set("Content-Type", contentTypeJSON)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("创建分享失败: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("创建分享 status=%d body=%s", resp.StatusCode, raw)
	}
	var shareResp struct {
		Token string `json:"token"`
	}
	if uerr := json.Unmarshal(raw, &shareResp); uerr != nil || shareResp.Token == "" {
		t.Fatalf("解析 token 失败: %v body=%s", uerr, raw)
	}
	token := shareResp.Token

	do := func(method string, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		req, nerr := http.NewRequest(method, url+"/s/"+token, nil)
		if nerr != nil {
			t.Fatalf("构造访问请求失败: %v", nerr)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		r, derr := client.Do(req)
		if derr != nil {
			t.Fatalf("访问失败: %v", derr)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r, b
	}

	head, _ := do(http.MethodHead, nil)
	lastMod := head.Header.Get("Last-Modified")
	if head.StatusCode != http.StatusOK || lastMod == "" {
		t.Fatalf("HEAD 应 200 且带 Last-Modified, status=%d last-mod=%q", head.StatusCode, lastMod)
	}

	// 匹配的日期校验器 ⇒ 206 只下发前 10 字节。
	rng, got := do(http.MethodGet, map[string]string{"Range": "bytes=0-9", "If-Range": lastMod})
	if rng.StatusCode != http.StatusPartialContent || string(got) != string(body[:10]) {
		t.Fatalf("If-Range 匹配应 206 且 10 字节: status=%d len=%d body=%q", rng.StatusCode, len(got), got)
	}

	// 旧日期 / ETag（无 ETag 校验器）⇒ 忽略 Range 回 200 全量。
	for name, validator := range map[string]string{
		"old-date": "Wed, 21 Oct 2015 07:28:00 GMT",
		"etag":     `"some-etag"`,
	} {
		full, data := do(http.MethodGet, map[string]string{"Range": "bytes=0-9", "If-Range": validator})
		if full.StatusCode != http.StatusOK || string(data) != string(body) || full.Header.Get("Content-Range") != "" {
			t.Fatalf("If-Range %s 应忽略 Range 回 200 全量: status=%d len=%d CR=%q", name, full.StatusCode, len(data), full.Header.Get("Content-Range"))
		}
	}

	// HEAD 同样遵循 If-Range：旧日期 ⇒ 200 全量长度（非 206 局部长度）。
	h2, _ := do(http.MethodHead, map[string]string{"Range": "bytes=0-9", "If-Range": "Wed, 21 Oct 2015 07:28:00 GMT"})
	if h2.StatusCode != http.StatusOK || h2.Header.Get("Content-Length") != "36" || h2.Header.Get("Content-Range") != "" {
		t.Fatalf("HEAD If-Range 不匹配应 200 全量: status=%d CL=%q CR=%q", h2.StatusCode, h2.Header.Get("Content-Length"), h2.Header.Get("Content-Range"))
	}
}
