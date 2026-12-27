// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestShare_CreateAcceptsNumericTTL 锁定 docs 约定的纯数字 TTL（JSON number，如 {"ttl":7} = 7 天）；
// 此前 shareCreateRequest.TTL 是 string ⇒ JSON number 直接解码失败（请求体解析失败）。
func TestShare_CreateAcceptsNumericTTL(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)
	body := []byte("numeric-ttl-share")
	status, respBody := uploadFile(t, url, "ttl-num.txt", body, map[string]string{"X-File-Checksum": sha256hex(body)})
	if status != http.StatusOK {
		t.Fatalf("上传失败 status=%d body=%s", status, respBody)
	}
	client := &http.Client{Transport: netutil.IsolatedTransport()}
	t.Cleanup(client.CloseIdleConnections)

	post := func(payload string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, url+"/api/shares", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("构造请求失败: %v", err)
		}
		req.Header.Set("Content-Type", contentTypeJSON)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	code, out := post(`{"filename":"ttl-num.txt","ttl":7}`)
	if code != http.StatusOK || out["success"] != true {
		t.Fatalf("数值 TTL=7 应创建成功, status=%d out=%v", code, out)
	}
	createdAt, _ := out["created_at"].(string)
	expiresAt, _ := out["expires_at"].(string)
	ct, cterr := time.Parse(time.RFC3339, createdAt)
	et, eterr := time.Parse(time.RFC3339, expiresAt)
	if cterr != nil || eterr != nil {
		t.Fatalf("时间格式非法: created=%q expires=%q", createdAt, expiresAt)
	}
	if d := et.Sub(ct); d < 7*24*time.Hour-time.Minute || d > 7*24*time.Hour+time.Minute {
		t.Fatalf("数值 TTL=7 应约 7 天, got %v", d)
	}

	// 字符串 "7"（既有支持）仍应等价。
	code, out = post(`{"filename":"ttl-num.txt","ttl":"7"}`)
	if code != http.StatusOK || out["success"] != true {
		t.Fatalf("字符串 TTL=\"7\" 应仍成功, status=%d out=%v", code, out)
	}

	// 非字符串/数值（如 bool）明确 400。
	code, _ = post(`{"filename":"ttl-num.txt","ttl":true}`)
	if code != http.StatusBadRequest {
		t.Fatalf("非法类型 TTL=true 应 400, got %d", code)
	}
}

// TestShare_CreateRejectsNegativeMaxDownloads 锁定负数 max_downloads 显式 400（不得被当作 0=不限）。
func TestShare_CreateRejectsNegativeMaxDownloads(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)
	body := []byte("negative-max-share")
	status, respBody := uploadFile(t, url, "max-neg.txt", body, map[string]string{"X-File-Checksum": sha256hex(body)})
	if status != http.StatusOK {
		t.Fatalf("上传失败 status=%d body=%s", status, respBody)
	}
	client := &http.Client{Transport: netutil.IsolatedTransport()}
	t.Cleanup(client.CloseIdleConnections)

	req, err := http.NewRequest(http.MethodPost, url+"/api/shares", strings.NewReader(`{"filename":"max-neg.txt","max_downloads":-1}`))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", contentTypeJSON)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("max_downloads=-1 应 400, got %d body=%s", resp.StatusCode, raw)
	}
}
