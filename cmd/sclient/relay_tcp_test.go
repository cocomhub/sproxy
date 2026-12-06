// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/relaystream"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	_ "github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin" // 注册内置 tcp 传输
)

// TestRelayStart_TCPTransport_NoWS_RelayDial 是子任务 5 DoD 的 CLI 级验证：
// 经真实 runRelayOnce（--transport tcp）注册叶子到**无 WS** 的 hub，再经
// relay dial 语义（/api/relay/stream）拨号 echo 服务成功。
//
// 拓扑：echo server ⇄ leaf(relay.Serve, 出口模式, 服务宣告 echo) ⇄ hub(裸 TCP)
// ⇄ RelayStreamHandler ⇄ caller(原始 TCP CONNECT 风格)。
func TestRelayStart_TCPTransport_NoWS_RelayDial(t *testing.T) {
	// 60s = 正常预算的 3 倍（AGENTS.md：`-race` 下含 goroutine 的用例耗时显著增加）。
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	const (
		ak = "ak-relay-tcp-000000000000000000000"
		sk = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	echoAddr := startTestEchoServer(t)
	rt, hubAddr := startTestHubTCP(ctx, t, ak, sk)
	leafErr := startTestRelayLeaf(ctx, "tcp", "leaf-cli-tcp", hubAddr, echoAddr, ak, sk)

	testutil.WaitFor(t, 30*time.Second, func() bool { return rt.Has("leaf-cli-tcp") },
		"leaf-cli-tcp not registered in time")

	assertRelayStreamEcho(t, rt, "leaf-cli-tcp", echoAddr, []byte("cli-tcp-relay-dial-ok"))

	cancel()
	select {
	case <-leafErr:
	case <-time.After(2 * time.Second):
		t.Fatal("runRelayOnce 未退出")
	}
}

// startTestEchoServer 起一个回显 TCP 服务（io.Copy 双向回写），返回其监听地址。
func startTestEchoServer(t *testing.T) string {
	t.Helper()
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echoLn.Close() })
	go func() {
		for {
			c, aerr := echoLn.Accept()
			if aerr != nil {
				return
			}
			go func(cn net.Conn) {
				defer cn.Close()
				_, _ = io.Copy(cn, cn)
			}(c)
		}
	}()
	return echoLn.Addr().String()
}

// startTestHubTCP 起一个仅裸 TCP（无 WS）的 hub（SproxySig 准入），返回路由表与地址。
func startTestHubTCP(ctx context.Context, t *testing.T, ak, sk string) (*hub.MeshRouteTable, string) {
	t.Helper()
	rt := hub.NewMeshRouteTable()
	hs := hub.NewHubServer(rt, hub.NewAuthenticator(accesskey.NewRingFromKeyPairs([]accesskey.KeyPair{{Key: ak, Secret: sk}})), testutil.DiscardLogger())
	ln, err := hs.ListenTCP(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() { _ = hs.AcceptTCP(ctx, ln) }()
	return rt, ln.(interface{ Addr() net.Addr }).Addr().String()
}

// startTestRelayLeaf 以真实 runRelayOnce 启动叶子节点（出口模式 + echo 服务宣告），
// 返回其退出错误通道。
func startTestRelayLeaf(ctx context.Context, transport, nodeID, hubAddr, echoAddr, ak, sk string) chan error {
	leafErr := make(chan error, 1)
	go func() {
		p := &relayStartParams{
			transport: transport, nodeID: nodeID, hubURL: hubAddr, local: "http://127.0.0.1:1",
			accessKey: ak, accessKeySecret: sk, accessKeyID: "",
			dialAllow: true, services: []string{"echo:" + echoAddr},
		}
		leafErr <- runRelayOnce(ctx, p, "", hub.DefaultVirtualSubnet, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	return leafErr
}

// assertRelayStreamEcho 经 RelayStreamHandler + 原始 TCP CONNECT 风格拨号（等价 relay
// dial 的 HTTP 面 /api/relay/stream）验证双向字节流回显。
func assertRelayStreamEcho(t *testing.T, rt *hub.MeshRouteTable, target, echoAddr string, payload []byte) {
	t.Helper()
	h := relaystream.New(rt, testutil.DiscardLogger())
	tsrv := httptest.NewServer(h)
	defer tsrv.Close()

	srvAddr := strings.TrimPrefix(tsrv.URL, "http://")
	// **必须带超时**（2026-12-04 修 CI flake）：此前 `net.Dial` 与后续读写**都没有 deadline**，
	// 一旦对端（QUIC 传输的 hub）在 CI 的低核/竞态环境下握手卡住，这里会**永久阻塞**，
	// 只能等 `go test` 的 5 分钟硬超时（实测 `panic: test timed out after 5m0s`，卡在 4m59s）。
	// 加 deadline 后：卡住会以明确的错误快速失败，不再拖垮整个 Test Sub-Modules job。
	conn, err := net.DialTimeout("tcp", srvAddr, 10*time.Second)
	if err != nil {
		t.Fatalf("连接 relay 流端点失败: %v", err)
	}
	defer conn.Close()
	// 整体 IO 上限（含 QUIC 握手 + 回显往返）：失败要快、原因要明确。
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	body, _ := json.Marshal(relaystream.RelayStreamRequest{Target: target, Type: "tcp", Addr: echoAddr})
	reqLine := fmt.Sprintf("POST /api/relay/stream HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", srvAddr, len(body))
	if _, werr := io.WriteString(conn, reqLine); werr != nil {
		t.Fatal(werr)
	}
	if _, werr := conn.Write(body); werr != nil {
		t.Fatal(werr)
	}

	br := bufio.NewReader(conn)
	readRelayStreamResponse(t, br)

	if _, werr := conn.Write(payload); werr != nil {
		t.Fatalf("写失败: %v", werr)
	}
	got := make([]byte, len(payload))
	if _, rerr := io.ReadFull(conn, got); rerr != nil {
		t.Fatalf("读失败: %v", rerr)
	}
	if string(got) != string(payload) {
		t.Fatalf("echo 不匹配: got %q want %q", got, payload)
	}
}

// readRelayStreamResponse 读取并校验中继流响应：状态行含 200（否则附带响应体报错），
// 随后跳过剩余响应头直至空行。
func readRelayStreamResponse(t *testing.T, br *bufio.Reader) {
	t.Helper()
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(statusLine, " 200 ") {
		rest, _ := io.ReadAll(io.LimitReader(br, 4<<10))
		t.Fatalf("hub 返回 %s%s", strings.TrimSpace(statusLine), rest)
	}
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil {
			t.Fatal(rerr)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
}

// TestRelayStartCmd_TransportFlag 验证 --transport flag 默认值与取值校验。
func TestRelayStartCmd_TransportFlag(t *testing.T) {
	t.Parallel()
	cmd := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	f := cmd.Flags().Lookup("transport")
	if f == nil {
		t.Fatal("missing --transport flag")
	}
	if f.DefValue != "ws" {
		t.Fatalf("expected default transport 'ws', got %q", f.DefValue)
	}
	// 非法取值应报错
	cmd2 := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	_ = cmd2.Flags().Set("transport", "udp")
	if err := cmd2.RunE(cmd2, nil); err == nil {
		t.Fatal("expected error for invalid transport value")
	}
}

// TestRelayStartCmd_TransportFlag_Quic 验证 --transport quic 是合法取值
// （QUIC 传输装配后合法值扩展为 ws/tcp/quic）。
func TestRelayStartCmd_TransportFlag_Quic(t *testing.T) {
	t.Parallel()
	// 注入已取消 ctx：runRelayOnce 的 access_key_secret 空错误会触发重连循环，
	// 取消 ctx 使其在首次返回时被 runRelayWithRetry 的 ctx.Err() 门控拦截立即返回
	// （验证 quic 通过白名单，而非卡在重连）。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd.SetContext(ctx)
	_ = cmd.Flags().Set("transport", "quic")
	err := cmd.RunE(cmd, nil)
	if err == nil {
		t.Fatal("expected error: quic transport requires access_key_secret (fail-closed)")
	}
	if strings.Contains(err.Error(), "未知传输层") {
		t.Fatalf("expected quic to be accepted by transport whitelist, got unknown transport: %v", err)
	}
	if !strings.Contains(err.Error(), "access_key_secret") {
		t.Fatalf("expected access_key_secret error for quic transport, got: %v", err)
	}
	// 非法取值仍报错
	cmd2 := NewCmdRelayStart(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd2.SetContext(ctx)
	_ = cmd2.Flags().Set("transport", "sctp")
	if err := cmd2.RunE(cmd2, nil); err == nil {
		t.Fatal("expected error for invalid transport value sctp")
	}
}

// tryRelayStreamEcho 是 `assertRelayStreamEcho` 的**可重试**版本：返回错误而不是 Fatal，
// 供"QUIC 握手偶发慢"的用例重试（见 relay_quic_test.go 的说明）。
func tryRelayStreamEcho(rt *hub.MeshRouteTable, target, echoAddr string, payload []byte) error {
	h := relaystream.New(rt, testutil.DiscardLogger())
	tsrv := httptest.NewServer(h)
	defer tsrv.Close()

	srvAddr := strings.TrimPrefix(tsrv.URL, "http://")
	conn, err := net.DialTimeout("tcp", srvAddr, 10*time.Second)
	if err != nil {
		return fmt.Errorf("连接 relay 流端点: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	body, _ := json.Marshal(relaystream.RelayStreamRequest{Target: target, Type: "tcp", Addr: echoAddr})
	reqLine := fmt.Sprintf("POST /api/relay/stream HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", srvAddr, len(body))
	if _, werr := io.WriteString(conn, reqLine); werr != nil {
		return werr
	}
	if _, werr := conn.Write(body); werr != nil {
		return werr
	}

	br := bufio.NewReader(conn)
	statusLine, rerr := br.ReadString('\n')
	if rerr != nil {
		return fmt.Errorf("读状态行: %w", rerr)
	}
	if !strings.Contains(statusLine, " 200 ") {
		rest, _ := io.ReadAll(io.LimitReader(br, 4<<10))
		return fmt.Errorf("hub 返回 %s%s", strings.TrimSpace(statusLine), rest)
	}
	for {
		line, lerr := br.ReadString('\n')
		if lerr != nil {
			return lerr
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	if _, werr := conn.Write(payload); werr != nil {
		return fmt.Errorf("写失败: %w", werr)
	}
	got := make([]byte, len(payload))
	if _, rerr2 := io.ReadFull(conn, got); rerr2 != nil {
		return fmt.Errorf("读失败: %w", rerr2)
	}
	if string(got) != string(payload) {
		return fmt.Errorf("echo 不匹配: got %q want %q", got, payload)
	}
	return nil
}
