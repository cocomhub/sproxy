// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package relaystream

// forwarded_test.go 覆盖跨 hub 联邦转发面（此前 `serveForwarded` 8.7%、
// `forwardWithFailover` 0%、`netConnStream.Abort` 0%、`SetMetrics`/`SetFederation` 0%）：
//
//   - 装配注入器（metrics / federation）与清除语义；
//   - `serveForwarded` 的全部分支：无转发器 404、无联邦候选 404、路径头超限 400、
//     候选逐个失败的状态码上报（末次失败优先）、**首个 508 后的故障转移成功 + 数据面透传**；
//   - 跨 hub 转发请求带防环头（`X-Relay-Hop` / `X-Relay-Path`）且 `{target,type,addr}` 正确。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/federation"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// fakeFederationPeer 启动一个模拟「上游 hub」的 TCP 对端：读一条 HTTP 请求，交给
// respond 决定响应与后续行为。返回 `http://addr` 形式 URL 与收到的请求通道。
type fakeFederationPeer struct {
	url     string
	seenCh  chan *http.Request
	seenHop chan string
	seenPth chan string
}

func startFakeFederationPeer(t *testing.T, respond func(cn net.Conn, r *bufio.Reader, req *http.Request)) *fakeFederationPeer {
	t.Helper()
	ln, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr != nil {
		t.Fatalf("监听假联邦对端: %v", lerr)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &fakeFederationPeer{
		url:     "http://" + ln.Addr().String(),
		seenCh:  make(chan *http.Request, 4),
		seenHop: make(chan string, 4),
		seenPth: make(chan string, 4),
	}
	go func() {
		for {
			cn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				req, rerr := http.ReadRequest(r)
				if rerr != nil {
					return
				}
				p.seenCh <- req
				p.seenHop <- req.Header.Get(federation.RelayForwardHopHeader)
				p.seenPth <- req.Header.Get(federation.RelayForwardPathHeader)
				respond(c, r, req)
			}(cn)
		}
	}()
	return p
}

// rejectPeer 返回固定状态码（模拟「上游回 508 防环 / 404 目标不存在 / 502」）。
func rejectPeer(t *testing.T, status int, reason string) *fakeFederationPeer {
	t.Helper()
	return startFakeFederationPeer(t, func(cn net.Conn, _ *bufio.Reader, _ *http.Request) {
		_, _ = fmt.Fprintf(cn, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\n\r\n", status, reason)
	})
}

// newForwardedTestServer 起 handler（路由表为空 ⇒ 必走 serveForwarded）+ 带 mesh 的 mux。
func newForwardedTestServer(t *testing.T, h *RelayStreamHandler, mesh string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(withMeshForTest(r.Context(), mesh)))
	}))
	t.Cleanup(ts.Close)
	return ts
}

// newFedClient 构造带候选节点的 FederationClient（hubA/hubB 都上报 node-x@mesh）。
func newFedClient(t *testing.T, peers []hub.FederationPeer, nodeID, mesh string) *hub.FederationClient {
	t.Helper()
	fc, ferr := hub.NewFederationClient(peers, time.Minute, time.Second, testutil.DiscardLogger())
	if ferr != nil {
		t.Fatalf("NewFederationClient: %v", ferr)
	}
	t.Cleanup(fc.Close)
	cands := map[string][]hub.FederationNode{}
	for _, p := range peers {
		cands[p.ID] = []hub.FederationNode{{ID: hub.NodeID(nodeID), Mesh: mesh}}
	}
	fc.SetCandidatesForTest(cands)
	return fc
}

// TestRelayStreamHandler_SetMetricsAndFederation：装配注入器的设置与清除语义。
func TestRelayStreamHandler_SetMetricsAndFederation(t *testing.T) {
	t.Parallel()
	h := New(nil, nil)
	h.SetMetrics(&metrics.Metrics{})
	if h.metrics == nil {
		t.Fatal("SetMetrics 应写入 metrics 字段")
	}
	h.Close() // 未装配 forwarder ⇒ nil 安全

	// SetFederation(nil) 清除（原本未装配也不得 panic）。
	h.SetFederation(nil, "")
	if h.forwarder != nil {
		t.Fatal("SetFederation(nil) 应保持 forwarder 为 nil")
	}

	fc := newFedClient(t, []hub.FederationPeer{{ID: "hubB", URL: "http://127.0.0.1:1"}}, "node-x", "m1")
	h.SetFederation(fc, "hubSelf")
	if h.forwarder == nil {
		t.Fatal("SetFederation(fc) 应装配转发器")
	}
	// Clear：nil 清除并回到「404 无转发器」行为。
	h.SetFederation(nil, "")
	if h.forwarder != nil {
		t.Fatal("SetFederation(nil) 应清除 forwarder")
	}
	// 再次装配后再 Close（装配根生命周期收尾）→ forwarder 仍可 nil 安全 Close。
	h.SetFederation(fc, "hubSelf")
	h.Close()
	h.Close() // 幂等（forwarder.Close 可重入）
}

// TestServeForwarded_NotFoundAndBadPath：无转发器 / 无联邦候选 ⇒ 404；路径头超限 ⇒ 400。
func TestServeForwarded_NotFoundAndBadPath(t *testing.T) {
	t.Parallel()
	post := func(t *testing.T, ts *httptest.Server, pathHeader string) (int, string) {
		t.Helper()
		body, _ := json.Marshal(RelayStreamRequest{Target: "node-x", Type: "tcp", Addr: "10.0.0.9:22"})
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/relay/stream", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		if pathHeader != "" {
			req.Header.Set(federation.RelayForwardPathHeader, pathHeader)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求: %v", err)
		}
		defer resp.Body.Close()
		msg, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(msg)
	}
	_ = post

	// 1) 未装配转发器 ⇒ 404「目标节点 node-x 未找到」。
	h1 := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	ts1 := newForwardedTestServer(t, h1, "m1")
	body, _ := json.Marshal(RelayStreamRequest{Target: "node-x", Type: "tcp", Addr: "10.0.0.9:22"})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts1.URL+"/api/relay/stream", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts1.Client().Do(req)
	if err != nil {
		t.Fatalf("请求: %v", err)
	}
	msg, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(msg), "未找到") {
		t.Fatalf("无转发器应 404，got %d %s", resp.StatusCode, msg)
	}

	// 2) 有转发器但候选为空（mesh 不匹配）⇒ 404。
	peer := rejectPeer(t, http.StatusBadGateway, "Bad Gateway")
	fc := newFedClient(t, []hub.FederationPeer{{ID: "hubA", URL: peer.url}}, "node-x", "mesh-other")
	h2 := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	h2.SetFederation(fc, "hubSelf")
	ts2 := newForwardedTestServer(t, h2, "m1")
	req2, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts2.URL+"/api/relay/stream", strings.NewReader(string(body)))
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := ts2.Client().Do(req2)
	if err != nil {
		t.Fatalf("请求2: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("mesh 不匹配候选应 404，got %d", resp2.StatusCode)
	}

	// 3) 路径头超限 ⇒ 400（在拨号前拦截）。
	fc3 := newFedClient(t, []hub.FederationPeer{{ID: "hubA", URL: peer.url}}, "node-x", "m1")
	h3 := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	h3.SetFederation(fc3, "hubSelf")
	ts3 := newForwardedTestServer(t, h3, "m1")
	req3, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts3.URL+"/api/relay/stream", strings.NewReader(string(body)))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set(federation.RelayForwardPathHeader, strings.Repeat("h,", MaxRelayPathBytes/2+1))
	resp3, err := ts3.Client().Do(req3)
	if err != nil {
		t.Fatalf("请求3: %v", err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusBadRequest {
		t.Fatalf("路径头超限应 400，got %d", resp3.StatusCode)
	}
}

// TestServeForwarded_FailoverStatusReporting：候选逐个失败时按**末次**失败上报；
// 全部 508 时仍是 508（防环状态不得被 502 覆盖）。
func TestServeForwarded_FailoverStatusReporting(t *testing.T) {
	t.Parallel()
	body, _ := json.Marshal(RelayStreamRequest{Target: "node-x", Type: "tcp", Addr: "10.0.0.9:22"})

	do := func(t *testing.T, peers []*fakeFederationPeer) (int, string) {
		t.Helper()
		fps := make([]hub.FederationPeer, 0, len(peers))
		for i, p := range peers {
			fps = append(fps, hub.FederationPeer{ID: fmt.Sprintf("hub%c", 'A'+i), URL: p.url})
		}
		fc := newFedClient(t, fps, "node-x", "m1")
		h := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
		h.SetFederation(fc, "hubSelf")
		ts := newForwardedTestServer(t, h, "m1")
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/api/relay/stream", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("请求: %v", err)
		}
		defer resp.Body.Close()
		msg, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(msg)
	}

	// 首个 508、次个 502 ⇒ 报末次失败 502（并带对端 ID）。
	a := rejectPeer(t, http.StatusLoopDetected, "Loop Detected")
	b := rejectPeer(t, http.StatusBadGateway, "Bad Gateway")
	code, msg := do(t, []*fakeFederationPeer{a, b})
	if code != http.StatusBadGateway || !strings.Contains(msg, "hubB") {
		t.Fatalf("末次失败应上报 502（hubB），got %d %s", code, msg)
	}

	// 两个都 508 ⇒ 508 防环透传。
	c := rejectPeer(t, http.StatusLoopDetected, "Loop Detected")
	d := rejectPeer(t, http.StatusLoopDetected, "Loop Detected")
	code, msg = do(t, []*fakeFederationPeer{c, d})
	// 消息必须取状态行 reason（`Loop Detected`），**不得把响应头文本（`Content-Length: 0`）
	// 当成原因**暴露给客户端。
	if code != http.StatusLoopDetected || !strings.Contains(msg, "Loop Detected") || strings.Contains(msg, "Content-Length") {
		t.Fatalf("全部 508 应透传 508 且消息为状态行 reason，got %d %q", code, msg)
	}
}

// TestServeForwarded_FailoverSuccessAndPump：首个对端 508 → 故障转移到次个成功 →
// 升级为原始 TCP 并双向泵送；同时断言防环头与请求体。
func TestServeForwarded_FailoverSuccessAndPump(t *testing.T) {
	t.Parallel()
	// 成功对端：先读尽请求体（否则残留字节会被当成数据面），写 200 后回显数据面。
	sawBody := make(chan string, 2)
	good := startFakeFederationPeer(t, func(cn net.Conn, r *bufio.Reader, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		sawBody <- string(raw)
		_, _ = io.WriteString(cn, "HTTP/1.1 200 Connection Established\r\nContent-Length: 0\r\n\r\n")
		buf := make([]byte, 64)
		for range 2 {
			n, rerr := r.Read(buf)
			if n > 0 {
				_, _ = cn.Write(append([]byte("ECHO:"), buf[:n]...))
			}
			if rerr != nil {
				return
			}
		}
	})
	bad := rejectPeer(t, http.StatusLoopDetected, "Loop Detected")

	fc := newFedClient(t, []hub.FederationPeer{
		{ID: "hubA", URL: bad.url},
		{ID: "hubB", URL: good.url},
	}, "node-x", "m1")
	h := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	h.SetFederation(fc, "hubSelf")
	ts := newForwardedTestServer(t, h, "m1")

	addr := strings.TrimPrefix(ts.URL, "http://")
	conn, derr := net.Dial("tcp", addr)
	if derr != nil {
		t.Fatalf("拨号测试服务: %v", derr)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	reqBody, _ := json.Marshal(RelayStreamRequest{Target: "node-x", Type: "tcp", Addr: "10.0.0.9:22"})
	rawReq := fmt.Sprintf("POST /api/relay/stream HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", addr, len(reqBody))
	if _, werr := io.WriteString(conn, rawReq); werr != nil {
		t.Fatal(werr)
	}
	if _, werr := conn.Write(reqBody); werr != nil {
		t.Fatal(werr)
	}
	br := bufio.NewReader(conn)
	statusLine, rerr := br.ReadString('\n')
	if rerr != nil {
		t.Fatalf("读状态行: %v", rerr)
	}
	if !strings.Contains(statusLine, "200") {
		t.Fatalf("故障转移成功后应 200，got %q", statusLine)
	}
	// 消费响应头到空行。
	for {
		line, lerr := br.ReadString('\n')
		if lerr != nil {
			t.Fatalf("读响应头: %v", lerr)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	// 数据面透传（客户端 ↔ 对端）。
	for _, payload := range []string{"ping-1", "ping-2"} {
		if _, werr := io.WriteString(conn, payload); werr != nil {
			t.Fatalf("写数据面: %v", werr)
		}
		buf := make([]byte, len("ECHO:")+len(payload))
		if _, rerr := io.ReadFull(br, buf); rerr != nil {
			t.Fatalf("读数据面: %v", rerr)
		}
		if want := "ECHO:" + payload; string(buf) != want {
			t.Fatalf("数据面回包 = %q, want %q", buf, want)
		}
	}

	// 断言防环头与请求体（首个对端 508、次个成功）：
	// hop=1（入站无跳数）、path=hubSelf,hubB（本 hub 身份 + 下一跳 peer ID）。
	hop := <-good.seenHop
	pth := <-good.seenPth
	if hop != "1" {
		t.Fatalf("X-Relay-Hop = %q, want 1", hop)
	}
	if pth != "hubSelf,hubB" {
		t.Fatalf("X-Relay-Path = %q, want hubSelf,hubB", pth)
	}
	// 请求体字段（target/type/addr）。
	raw := <-sawBody
	var fwd struct {
		Target string `json:"target"`
		Type   string `json:"type"`
		Addr   string `json:"addr"`
	}
	if err := json.Unmarshal([]byte(raw), &fwd); err != nil {
		t.Fatalf("转发请求体 JSON: %v (%s)", err, raw)
	}
	if fwd.Target != "node-x" || fwd.Type != "tcp" || fwd.Addr != "10.0.0.9:22" {
		t.Fatalf("转发请求体不符: %+v", fwd)
	}
}

// TestNetConnStream_Abort：Abort 退化为 Close（非阻塞且幂等）。
func TestNetConnStream_Abort(t *testing.T) {
	t.Parallel()
	c1, c2 := net.Pipe()
	defer c2.Close()
	s := netConnStream{Conn: c1}
	if err := s.Abort(); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if _, err := c1.Write([]byte("x")); err == nil {
		t.Fatal("Abort 后写入应失败（连接已关闭）")
	}
}
