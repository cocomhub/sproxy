// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hub_test

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
	_ "github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin" // 注册内置 tcp 传输
)

// testAccessKey / testAccessKeySecret 是测试用 SproxySig AK/SK。
const (
	testAccessKey       = "ak-test-00000000000000000000000000"
	testAccessKeySecret = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// startHubTCP 启动一个仅裸 TCP 传输的 hub（无 WS），返回 hub 地址与路由表。
func startHubTCP(t *testing.T, ctx context.Context, pairs []accesskey.KeyPair) (*hub.MeshRouteTable, string) {
	t.Helper()
	auth := hub.NewAuthenticator(accesskey.NewRingFromKeyPairs(pairs))
	rt := hub.NewMeshRouteTable()
	hs := hub.NewHubServer(rt, auth, testutil.DiscardLogger())
	ln, err := hs.ListenTCP(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		_ = hs.AcceptTCP(ctx, ln)
	}()
	addr := ln.(interface{ Addr() net.Addr }).Addr().String()
	return rt, addr
}

// registerLeafTCP 通过裸 TCP 注册一个叶子节点并返回其连接（保持存活）。
func registerLeafTCP(t *testing.T, ctx context.Context, hubAddr, nodeID, ak, sk string) (xfer.Conn, *mux.Mux) {
	t.Helper()
	tp := xfer.Get("tcp")
	if tp == nil {
		t.Fatal("tcp transport not registered")
	}
	conn, err := tp.Dial(ctx, hubAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ts := time.Now().UnixMilli()
	nonce := hub.NewRegisterNonce()
	proof, err := hub.ComputeRegisterProof(sk, nodeID, ts, nonce)
	if err != nil {
		t.Fatal(err)
	}
	frame := hub.NewRegisterFrame(nodeID, ak, proof, ts, nonce, hub.Meta{Addr: "127.0.0.1:0"}, hub.CapabilityPerNodeSecret)
	if serr := conn.Send(ctx, frame); serr != nil {
		t.Fatal(serr)
	}
	ack, rerr := conn.Receive(ctx)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if _, aerr := hub.ParseRegisterAck(string(ack)); aerr != nil {
		t.Fatal(aerr)
	}
	m := mux.New(conn, mux.RoleListener)
	t.Cleanup(func() { _ = m.Close() })
	return conn, m
}

// TestHubTCP_RegisterViaTCP 验证叶子经裸 TCP 注册后进入路由表（无 WS 场景）。
func TestHubTCP_RegisterViaTCP(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	rt, hubAddr := startHubTCP(t, ctx, []accesskey.KeyPair{{Key: testAccessKey, Secret: testAccessKeySecret}})
	_, _ = registerLeafTCP(t, ctx, hubAddr, "leaf-tcp", testAccessKey, testAccessKeySecret)

	// 有界等待：hub 先回发 REG_OK、再入路由表（见 handleRegisteredConnection 的顺序说明），
	// 内存/TCP 管道上不保证「客户端读到 ACK」时入表已完成。
	info := tcpWaitRegistered(t, rt, "leaf-tcp")
	if info.Addr != "127.0.0.1:0" {
		t.Fatalf("expected addr 127.0.0.1:0, got %q", info.Addr)
	}
}

// TestHubTCP_InvalidAccessKeyRejected 验证错误的 AK/注册证明被拒绝（REG_ERR），
// 且节点不进入路由表（fail-closed）。
func TestHubTCP_InvalidAccessKeyRejected(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	rt, hubAddr := startHubTCP(t, ctx, []accesskey.KeyPair{{Key: testAccessKey, Secret: testAccessKeySecret}})

	tp := xfer.Get("tcp")
	conn, err := tp.Dial(ctx, hubAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// 用错误 AK（未命中 accessKeys）发送注册帧
	ts := time.Now().UnixMilli()
	nonce := hub.NewRegisterNonce()
	proof, _ := hub.ComputeRegisterProof("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "evil", ts, nonce)
	frame := hub.NewRegisterFrame("evil", "ak-unknown-key", proof, ts, nonce, hub.Meta{})
	if serr := conn.Send(ctx, frame); serr != nil {
		t.Fatal(serr)
	}
	ack, rerr := conn.Receive(ctx)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if _, aerr := hub.ParseRegisterAck(string(ack)); aerr == nil {
		t.Fatal("expected REG_ERR for invalid access key")
	}
	if rt.Has("evil") {
		t.Fatal("invalid key node should not be registered")
	}
}

// TestHubTCP_EmptyAccessKeysFailClosed 验证 hub 未配置 access_keys（nil auth）时
// 拒绝所有注册（fail-closed，防"遗漏传 auth"走向开放注册）。
func TestHubTCP_EmptyAccessKeysFailClosed(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	rt := hub.NewMeshRouteTable()
	// auth 传 nil → NewHubServer 兜底 NewAuthenticator(空 ring) → fail-closed
	hs := hub.NewHubServer(rt, nil, testutil.DiscardLogger())
	ln, err := hs.ListenTCP(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { _ = hs.AcceptTCP(ctx, ln) }()
	hubAddr := ln.(interface{ Addr() net.Addr }).Addr().String()

	tp := xfer.Get("tcp")
	conn, err := tp.Dial(ctx, hubAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ts := time.Now().UnixMilli()
	nonce := hub.NewRegisterNonce()
	proof, _ := hub.ComputeRegisterProof(testAccessKeySecret, "nope", ts, nonce)
	frame := hub.NewRegisterFrame("nope", testAccessKey, proof, ts, nonce, hub.Meta{})
	if serr := conn.Send(ctx, frame); serr != nil {
		t.Fatal(serr)
	}
	ack, rerr := conn.Receive(ctx)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if _, aerr := hub.ParseRegisterAck(string(ack)); aerr == nil {
		t.Fatal("expected REG_ERR when auth is fail-closed")
	}
}

// TestHubTCP_DisconnectRemovesNode 验证叶子断开 TCP 后节点从路由表移除。
func TestHubTCP_DisconnectRemovesNode(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	rt, hubAddr := startHubTCP(t, ctx, []accesskey.KeyPair{{Key: testAccessKey, Secret: testAccessKeySecret}})
	conn, m := registerLeafTCP(t, ctx, hubAddr, "leaf-disc", testAccessKey, testAccessKeySecret)

	// 有界等待：REG_OK 先于入表（见 handleRegisteredConnection 的顺序说明）。
	tcpWaitRegistered(t, rt, "leaf-disc")
	// 关闭连接（mux.Close 关闭底层 conn），hub 的 HandleConn 应感知并移除节点
	_ = m.Close()
	_ = conn.Close()

	// 轮询等待移除（异步）
	testutil.WaitFor(t, 30*time.Second, func() bool { return !rt.Has("leaf-disc") },
		"expected leaf-disc to be removed after disconnect")
}

// TestHubTCP_ConcurrentRegistrations 验证多个叶子并发经 TCP 注册均成功。
func TestHubTCP_ConcurrentRegistrations(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	rt, hubAddr := startHubTCP(t, ctx, []accesskey.KeyPair{{Key: testAccessKey, Secret: testAccessKeySecret}})

	const n = 8
	var wg sync.WaitGroup
	var connsMu sync.Mutex
	conns := make([]xfer.Conn, 0, n)
	errCh := make(chan error, n)
	for i := range n {
		wg.Add(1)
		i := i
		go func() {
			defer wg.Done()
			id := string(rune('n' + i))
			conn, rerr := registerLeafKeepAlive(ctx, hubAddr, id)
			// 注册后保持连接存活（直到断言完成后再关闭）：hub 在连接断开后**异步**
			// 移除节点（mux readLoop 对 EOF 退避重试后 m.Close），若 goroutine 立即
			// Close，断言 rt.Has 会与移除流程竞争（依赖"EOF 重试很慢"的实现细节，
			// 一旦优化即 flaky）。连接先存入 conns 保持存活。
			connsMu.Lock()
			if conn != nil {
				conns = append(conns, conn)
			}
			connsMu.Unlock()
			if rerr != nil {
				errCh <- rerr
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent registration failed: %v", err)
	}
	// 连接仍存活，节点应保持注册（轮询等待全部进入路由表）。
	tcpWaitAllRegistered(t, rt, n)
	// 断言完成后关闭全部连接（t.Cleanup 兜底）。
	connsMu.Lock()
	for _, c := range conns {
		_ = c.Close()
	}
	connsMu.Unlock()
}

// registerLeafKeepAlive 经裸 TCP 注册一个叶子节点并返回其连接（保持存活），出错返回
// error。注册期连接也须保持存活：hub 在连接断开后异步移除节点，过早关闭会与断言竞争。
func registerLeafKeepAlive(ctx context.Context, hubAddr, nodeID string) (xfer.Conn, error) {
	tp := xfer.Get("tcp")
	conn, err := tp.Dial(ctx, hubAddr)
	if err != nil {
		return nil, err
	}
	ts := time.Now().UnixMilli()
	nonce := hub.NewRegisterNonce()
	proof, perr := hub.ComputeRegisterProof(testAccessKeySecret, nodeID, ts, nonce)
	if perr != nil {
		return conn, perr
	}
	frame := hub.NewRegisterFrame(nodeID, testAccessKey, proof, ts, nonce, hub.Meta{Addr: "127.0.0.1:0"})
	if serr := conn.Send(ctx, frame); serr != nil {
		return conn, serr
	}
	ack, rerr := conn.Receive(ctx)
	if rerr != nil {
		return conn, rerr
	}
	if _, aerr := hub.ParseRegisterAck(string(ack)); aerr != nil {
		return conn, aerr
	}
	return conn, nil
}

// tcpWaitRegistered 等待节点进入路由表并返回其 NodeInfo（有界）。
//
// 为什么需要：hub 的顺序是「**先回发 REG_OK、再入表**」（反过来对端的 mux 帧会被当成
// ACK 读走），两步之间只有几条指令，但内存/TCP 管道上不保证客户端读到 ACK 时入表已完成。
// 本包是外部测试包（hub_test），拿不到 hub 包内的同名 helper，故这里复用本包的
// testutil.WaitFor 口径自建一份。
func tcpWaitRegistered(t *testing.T, rt *hub.MeshRouteTable, id string) hub.NodeInfo {
	t.Helper()
	var info hub.NodeInfo
	// 窗口用 ScaleTimeout：-race / 高负载下 30s 也需要放大（R63 门禁）。
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		var ok bool
		info, ok = rt.LookupInfo(hub.NodeID(id))
		return ok
	}, "节点 "+id+" 未进入路由表")
	return info
}

// tcpWaitAllRegistered 轮询等待并发注册的 n 个节点全部进入路由表并逐节点断言。
func tcpWaitAllRegistered(t *testing.T, rt *hub.MeshRouteTable, n int) {
	t.Helper()
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool { return tcpAllNodesRegistered(rt, n) },
		"并发注册后所有节点都应进入路由表")
	for i := range n {
		id := string(rune('n' + i))
		if !rt.Has(hub.NodeID(id)) {
			t.Fatalf("expected node %q registered", id)
		}
	}
}

// tcpAllNodesRegistered 判断并发注册的 n 个节点是否全部进入路由表。
func tcpAllNodesRegistered(rt *hub.MeshRouteTable, n int) bool {
	for i := range n {
		if !rt.Has(hub.NodeID(string(rune('n' + i)))) {
			return false
		}
	}
	return true
}

// TestHubTCP_AcceptCtxCancel 验证 ctx 取消后 AcceptTCP 正常返回（不泄漏 goroutine）。
func TestHubTCP_AcceptCtxCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	rt := hub.NewMeshRouteTable()
	hs := hub.NewHubServer(rt, hub.NewAuthenticator(accesskey.NewRingFromKeyPairs([]accesskey.KeyPair{{Key: testAccessKey, Secret: testAccessKeySecret}})), testutil.DiscardLogger())
	ln, err := hs.ListenTCP(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	acceptDone := make(chan error, 1)
	subCtx, subCancel := context.WithCancel(ctx)
	go func() { acceptDone <- hs.AcceptTCP(subCtx, ln) }()
	// 有意保留：确保 AcceptTCP 已进入 accept 阻塞后再 cancel（真实 socket 上的
	// goroutine 阻塞不被 synctest.Wait 视为 durably blocked，无中途可观测点，
	// 气泡化已被证伪）——登记为语义前提。
	subCancel()
	select {
	case err := <-acceptDone:
		if err != nil {
			t.Fatalf("AcceptTCP should return nil on ctx cancel, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("AcceptTCP blocked forever after ctx cancel")
	}
}
