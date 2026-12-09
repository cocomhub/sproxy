// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestNotifyFeedEndpoint 集成：路由挂载 + Content-Type + XML 可解析 + token 门。
func TestNotifyFeedEndpoint(t *testing.T) {
	t.Parallel()
	url, _, _ := newTestServer(t, func(c *config.Config) {
		c.Notify.Enabled = true
		c.Notify.Rules = []config.NotifyRule{{Action: "*", Channels: []string{"wecom"}}}
		c.Notify.Channels.Wecom.Webhook = "http://127.0.0.1:1" // 不实际发送（无事件）
	})
	cl := &http.Client{Transport: netutil.IsolatedTransport()}

	// RSS（默认）。
	resp, err := cl.Get(url + "/api/notify/feed")
	if err != nil {
		t.Fatalf("GET feed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("feed: status=%d body=%q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get(headerContentType); !strings.HasPrefix(ct, "application/rss+xml") {
		t.Fatalf("Content-Type = %q", ct)
	}
	var rssDoc struct {
		XMLName xml.Name `xml:"rss"`
		Channel struct {
			Items []struct{} `xml:"item"`
		} `xml:"channel"`
	}
	if err = xml.Unmarshal(body, &rssDoc); err != nil {
		t.Fatalf("解析 RSS: %v", err)
	}

	// Atom。
	resp2, err := cl.Get(url + "/api/notify/feed?format=atom")
	if err != nil {
		t.Fatalf("GET atom: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Fatalf("atom: status=%d body=%q", resp2.StatusCode, body2)
	}
	if ct := resp2.Header.Get(headerContentType); !strings.HasPrefix(ct, "application/atom+xml") {
		t.Fatalf("atom Content-Type = %q", ct)
	}
	var atomDoc struct {
		XMLName xml.Name `xml:"feed"`
	}
	if err = xml.Unmarshal(body2, &atomDoc); err != nil {
		t.Fatalf("解析 Atom: %v", err)
	}

	// token 门（独立服务，feed_token 非空）。
	const tok = "feed-tok"
	urlT, _, _ := newTestServer(t, func(c *config.Config) {
		c.Notify.Enabled = true
		c.Notify.Rules = []config.NotifyRule{{Action: "*", Channels: []string{"wecom"}}}
		c.Notify.Channels.Wecom.Webhook = "http://127.0.0.1:1"
		c.Notify.FeedToken = tok
	})
	resp401, err := cl.Get(urlT + "/api/notify/feed")
	if err != nil {
		t.Fatalf("GET feed(no token): %v", err)
	}
	io.Copy(io.Discard, resp401.Body)
	resp401.Body.Close()
	if resp401.StatusCode != 401 {
		t.Fatalf("无 token 应 401, got %d", resp401.StatusCode)
	}
	respOK, err := cl.Get(urlT + "/api/notify/feed?token=" + tok)
	if err != nil {
		t.Fatalf("GET feed(token): %v", err)
	}
	io.Copy(io.Discard, respOK.Body)
	respOK.Body.Close()
	if respOK.StatusCode != 200 {
		t.Fatalf("带 token 应 200, got %d", respOK.StatusCode)
	}
}

// TestNotifyEndpoints /api/notify/history 与 /api/notify/test（经 h 装配）。
func TestNotifyEndpoints(t *testing.T) {
	t.Parallel()
	// 装配带通知中心的服务（wecom 渠道 → mock webhook）。
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer srv.Close()
	url, _, _ := newTestServer(t, func(c *config.Config) {
		c.Notify.Enabled = true
		c.Notify.Rules = []config.NotifyRule{{Action: "*", Channels: []string{"wecom"}}}
		c.Notify.Channels.Wecom.Webhook = srv.URL
	})
	// 无凭据（allowInsecureLoopback）→ localMux 隧道内层或 authMiddleware……
	// newTestServer 是 noAuth（allowInsecureLoopback）→ /api/notify/history 应可读。
	resp, err := testutil.HTTPGet(url + "/api/notify/history")
	if err != nil {
		t.Fatalf("GET history: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "entries") {
		t.Fatalf("history: status=%d body=%q", resp.StatusCode, body[:min(len(body), 60)])
	}
	// POST test（自检 wecom 渠道）。
	req, _ := http.NewRequest(http.MethodPost, url+"/api/notify/test", nil)
	cl := &http.Client{Transport: netutil.IsolatedTransport()}
	resp2, err := cl.Do(req)
	if err != nil {
		t.Fatalf("POST test: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 200 || !strings.Contains(string(body2), `"wecom":"ok"`) {
		t.Fatalf("test: status=%d body=%q", resp2.StatusCode, body2)
	}
}
