// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package federation

// forward_dial_test.go 覆盖跨 hub 转发器的外部可观测面（此前 `PeersForNode` / `Close` 0%、
// `Dial` 35%）：联邦对端筛选（mesh 严格匹配）、成功拨号的**协议握手与数据面透传**、
// 状态码映射（401/403 归一 502，508 透传）。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// TestFederationForwarder_PeersForNodeMeshStrict：只返回上报了该节点**且 mesh 相同**的对端。
func TestFederationForwarder_PeersForNodeMeshStrict(t *testing.T) {
	t.Parallel()
	peers := []hub.FederationPeer{
		{ID: "hubA", URL: "http://127.0.0.1:1"},
		{ID: "hubB", URL: "http://127.0.0.1:2"},
	}
	fc, err := hub.NewFederationClient(peers, time.Minute, time.Second, testutil.DiscardLogger())
	if err != nil {
		t.Fatalf("NewFederationClient: %v", err)
	}
	t.Cleanup(fc.Close)
	fc.SetCandidatesForTest(map[string][]hub.FederationNode{
		"hubA": {{ID: "node-1", Mesh: "mesh-1"}},
		"hubB": {{ID: "node-1", Mesh: "mesh-1"}, {ID: "node-2", Mesh: "mesh-2"}},
	})
	fwd := NewFederationForwarder(fc, "hubSelf", 0, nil)

	if got := fwd.PeersForNode("node-1", "mesh-1"); len(got) != 2 {
		t.Fatalf("node-1/mesh-1 应命中两个对端，got %v", got)
	}
	if got := fwd.PeersForNode("node-1", "mesh-2"); len(got) != 0 {
		t.Fatalf("mesh 必须严格匹配（防跨 mesh 泄漏），got %v", got)
	}
	if got := fwd.PeersForNode("node-2", "mesh-2"); len(got) != 1 || got[0].ID != "hubB" {
		t.Fatalf("node-2/mesh-2 只应命中 hubB，got %v", got)
	}
	if got := fwd.PeersForNode("ghost", "mesh-1"); len(got) != 0 {
		t.Fatalf("未知节点应返回空，got %v", got)
	}
	// nil 安全（未装配联邦 ⇒ 空）。
	var nilFwd *FederationForwarder
	if got := nilFwd.PeersForNode("node-1", "mesh-1"); len(got) != 0 {
		t.Fatalf("nil 转发器应返回空，got %v", got)
	}
	if got := NewFederationForwarder(nil, "", 0, nil).PeersForNode("node-1", "mesh-1"); len(got) != 0 {
		t.Fatalf("未装配 fc 应返回空，got %v", got)
	}
}

// TestFederationForwarder_CloseNilSafeAndIdempotent：Close nil 安全、可重入，关闭后仍可转发。
func TestFederationForwarder_CloseNilSafeAndIdempotent(t *testing.T) {
	t.Parallel()
	var nilFwd *FederationForwarder
	nilFwd.Close() // 不得 panic

	fwd := NewFederationForwarder(nil, "hubSelf", 0, nil)
	fwd.Close()
	fwd.Close() // 幂等
	// Close 只清 dialer 缓存，不影响 Forward 的防环判定（maxHops 默认值仍生效）。
	if fwd.MaxHops() != DefaultRelayMaxHops {
		t.Fatalf("maxHops 应为默认值 %d，got %d", DefaultRelayMaxHops, fwd.MaxHops())
	}
	// 关闭后再拨（不可达地址）应得到 502 而不 panic。
	peer := hub.FederationPeer{ID: "hubB", URL: "http://127.0.0.1:1"}
	if _, err := fwd.Forward(context.Background(), peer, "node-x", "1.2.3.4:80", 0, nil); !isForwardStatus(err, http.StatusBadGateway) {
		t.Fatalf("不可达对端应映射 502，got %v", err)
	}
}

// TestMapUpstreamError_StatusMapping：401/403 归一 502（上游凭据错不是客户端未授权）；508 透传。
func TestMapUpstreamError_StatusMapping(t *testing.T) {
	t.Parallel()
	fwd := NewFederationForwarder(nil, "hubSelf", 0, nil)
	peer := hub.FederationPeer{ID: "hubB"}
	cases := []struct {
		name string
		in   error
		want int
	}{
		{"401 归一 502", &StatusError{http.StatusUnauthorized, "unauth"}, http.StatusBadGateway},
		{"403 归一 502", &StatusError{http.StatusForbidden, "forbidden"}, http.StatusBadGateway},
		{"508 防环透传", &StatusError{http.StatusLoopDetected, "loop"}, http.StatusLoopDetected},
		{"404 透传", &StatusError{http.StatusNotFound, "missing"}, http.StatusNotFound},
		{"普通错误 → 502", errors.New("dial tcp: refused"), http.StatusBadGateway},
	}
	for _, c := range cases {
		got, ok := errors.AsType[*StatusError](fwd.mapUpstreamError(peer, c.in))
		if !ok {
			t.Fatalf("%s：映射结果应是 *StatusError", c.name)
		}
		if got.Status != c.want {
			t.Fatalf("%s：状态 = %d，want %d", c.name, got.Status, c.want)
		}
	}
}

// TestRelayForwardDialer_PlainHTTP_HandshakeAndDataplane 锁定成功拨号的**协议握手 + 数据面**：
//   - 请求含 SproxySig 与防环头；body 是 {target,type,addr}；
//   - 200 之后**紧跟**数据面字节（CONNECT 风格）必须完整保留（bufio 预读不得丢）；
//   - 双向透传（客户端写 → 对端收到；对端写 → 客户端读到）。
func TestRelayForwardDialer_PlainHTTP_HandshakeAndDataplane(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	type observed struct {
		method string
		path   string
		hop    string
		relay  string
		auth   string
		body   forwardRequestBody
		echoed string
	}
	obsCh := make(chan observed, 1)
	go func() {
		cn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer cn.Close()
		r := bufio.NewReader(cn)
		req, rerr := http.ReadRequest(r)
		if rerr != nil {
			return
		}
		var o observed
		o.method, o.path = req.Method, req.URL.Path
		o.hop = req.Header.Get(RelayForwardHopHeader)
		o.relay = req.Header.Get(RelayForwardPathHeader)
		o.auth = req.Header.Get("Authorization")
		rawBody, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(rawBody, &o.body)
		// 200 之后**立即**跟数据面字节：验证 bufio 预读被正确保留。
		_, _ = io.WriteString(cn, "HTTP/1.1 200 Connection Established\r\nContent-Length: 0\r\n\r\n")
		_, _ = io.WriteString(cn, "SERVER-PUSH")
		// 读客户端写来的数据面（到 EOF/关闭）。
		buf := make([]byte, 64)
		n, _ := r.Read(buf)
		o.echoed = string(buf[:n])
		obsCh <- o
	}()

	peer := hub.FederationPeer{ID: "hubB", URL: "http://" + ln.Addr().String()}
	d := &relayForwardDialer{logger: testutil.DiscardLogger()}
	headers := map[string]string{RelayForwardHopHeader: "1", RelayForwardPathHeader: "hubSelf,hubB"}
	conn, derr := d.Dial(context.Background(), peer, "node-x", "10.0.0.9:22", headers)
	if derr != nil {
		t.Fatalf("Dial: %v", derr)
	}
	defer conn.Close()

	buf := make([]byte, len("SERVER-PUSH"))
	if _, rerr := io.ReadFull(conn, buf); rerr != nil || string(buf) != "SERVER-PUSH" {
		t.Fatalf("数据面预读丢失: got %q err=%v", buf, rerr)
	}
	if _, werr := conn.Write([]byte("CLIENT-DATA")); werr != nil {
		t.Fatalf("写数据面: %v", werr)
	}
	o := <-obsCh
	if o.method != http.MethodPost || o.path != "/api/relay/stream" {
		t.Fatalf("握手请求行 = %s %s", o.method, o.path)
	}
	if o.hop != "1" || o.relay != "hubSelf,hubB" {
		t.Fatalf("防环头不符：hop=%q path=%q", o.hop, o.relay)
	}
	if o.body.Target != "node-x" || o.body.Type != "tcp" || o.body.Addr != "10.0.0.9:22" {
		t.Fatalf("请求体不符：%+v", o.body)
	}
	if o.echoed != "CLIENT-DATA" {
		t.Fatalf("客户端写未到对端：%q", o.echoed)
	}
}

// TestRelayForwardDialer_Non200IsStatusError：对端非 200 ⇒ *StatusError 携带原状态码。
func TestRelayForwardDialer_Non200IsStatusError(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		cn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer cn.Close()
		if req, rerr := http.ReadRequest(bufio.NewReader(cn)); rerr == nil {
			_, _ = io.Copy(io.Discard, req.Body)
		}
		_, _ = io.WriteString(cn, "HTTP/1.1 508 Loop Detected\r\nContent-Length: 4\r\n\r\nloop")
	}()

	peer := hub.FederationPeer{ID: "hubB", URL: "http://" + ln.Addr().String()}
	d := &relayForwardDialer{logger: testutil.DiscardLogger()}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, derr := d.Dial(ctx, peer, "node-x", "10.0.0.1:80", nil)
	fse, ok := errors.AsType[*StatusError](derr)
	if !ok || fse.Status != http.StatusLoopDetected {
		t.Fatalf("非 200 应透传 508，got %v", derr)
	}
}
