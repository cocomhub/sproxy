// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package xfertest

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
)

// ConnFactory 是 Conn 行为测试的夹具生成函数。
type ConnFactory func(t *testing.T) (client, server xfer.Conn, cleanup func())

// ConnSuite 运行所有 Conn 接口一致性测试。
func ConnSuite(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Run("RoundTrip", func(t *testing.T) { testRoundTrip(t, factory) })
	t.Run("MultipleMessages", func(t *testing.T) { testMultipleMessages(t, factory) })
	t.Run("LargePayload", func(t *testing.T) { testLargePayload(t, factory) })
	t.Run("ConcurrentSend", func(t *testing.T) { testConcurrentSend(t, factory) })
	t.Run("CloseWhileBlocking", func(t *testing.T) { testCloseWhileBlocking(t, factory) })
	t.Run("ContextCancellation", func(t *testing.T) { testContextCancellation(t, factory) })
	t.Run("OrderedDelivery", func(t *testing.T) { testOrderedDelivery(t, factory) })
	t.Run("EmptyMessage", func(t *testing.T) { testEmptyMessage(t, factory) })
	t.Run("SendAfterClose", func(t *testing.T) { testSendAfterClose(t, factory) })
	t.Run("ReceiveOwnsBuffer", func(t *testing.T) { testReceiveOwnsBuffer(t, factory) })
	t.Run("SendDoesNotRetain", func(t *testing.T) { testSendDoesNotRetain(t, factory) })
}

func testRoundTrip(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	msg := []byte("hello")
	if err := client.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	got, err := server.Receive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("expected %q, got %q", msg, got)
	}
}

func testMultipleMessages(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	n := 100
	msgs := make([][]byte, n)
	for i := range n {
		msgs[i] = fmt.Appendf(nil, "msg-%d", i)
	}

	for i := range n {
		if err := client.Send(context.Background(), msgs[i]); err != nil {
			t.Fatal(err)
		}
	}

	for i := range n {
		got, err := server.Receive(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, msgs[i]) {
			t.Fatalf("msg %d: expected %q, got %q", i, msgs[i], got)
		}
	}
}

func testLargePayload(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	// 1 MiB - 1：WebSocket 传输的 maxMessageBytes 为 1 MiB（coder/websocket 的
	// SetReadLimit 内部 +1 余量，恰好等于上限会压线通过）。用 1 MiB - 1 留出
	// 安全余量，避免恰好压线导致测试脆弱（I19）。
	payload := make([]byte, 1<<20-1)
	rand.New(rand.NewSource(42)).Read(payload)

	if err := client.Send(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	got, err := server.Receive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("large payload mismatch")
	}
}

func testConcurrentSend(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	ctx := context.Background()
	n := 50
	var wg sync.WaitGroup
	wg.Add(n)

	for i := range n {
		msg := fmt.Appendf(nil, "concurrent-%d", i)
		go func() {
			defer wg.Done()
			if err := client.Send(ctx, msg); err != nil {
				t.Error(err)
			}
		}()
	}

	// Collect all messages on the server side.
	received := make(map[string]bool)
	for range n {
		got, err := server.Receive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		received[string(got)] = true
	}

	wg.Wait()

	if len(received) != n {
		t.Fatalf("expected %d unique messages, got %d", n, len(received))
	}
}

func testCloseWhileBlocking(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	ctx := context.Background()

	// 在后台 goroutine 中持续填充 channel 直到满。
	// 当 channel 满时 Send 阻塞，填充 goroutine 自然挂起。
	// 等 Close 释放后才继续（返回 error）。
	fillDone := make(chan struct{})
	go func() {
		defer close(fillDone)
		for range 2000 {
			if err := client.Send(ctx, []byte("fill")); err != nil {
				return
			}
		}
	}()

	// 给填充 goroutine 时间填满 channel（channel 容量 256）。
	time.Sleep(100 * time.Millisecond)

	// 启动另一个 goroutine，在 channel 满时阻塞。
	errCh := make(chan error, 1)
	go func() {
		errCh <- client.Send(ctx, []byte("should block"))
	}()

	time.Sleep(50 * time.Millisecond)

	// Close 中断所有阻塞的 Send。pipe 同步 close(closeCh) 释放等待的 goroutine；
	// WebSocket CloseNow() 中断 IO；QUIC/TCP close socket 后 Write 返回 error。
	client.Close()

	select {
	case <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for blocked Send to return after Close")
	}

	// Drain server to close cleanly.
	for {
		_, err := server.Receive(ctx)
		if err != nil {
			break
		}
	}
}

func testContextCancellation(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, _, cleanup := factory(t)
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// 尝试多次——Go select 的非确定性意味着消息可能入 channel
	// 而非选择 ctx.Done()，尽管 ctx 已取消。
	for range 10 {
		err := client.Send(ctx, []byte("cancel"))
		if err != nil {
			return // 成功检测到取消
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("expected error for cancelled context after 10 attempts")
}

func testOrderedDelivery(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	n := 50
	for i := range n {
		msg := fmt.Appendf(nil, "order-%d", i)
		if err := client.Send(context.Background(), msg); err != nil {
			t.Fatal(err)
		}
	}

	for i := range n {
		got, err := server.Receive(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("order-%d", i)
		if string(got) != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	}
}

func testEmptyMessage(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	if err := client.Send(context.Background(), []byte{}); err != nil {
		t.Fatal(err)
	}
	got, err := server.Receive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty, got %d bytes", len(got))
	}
}

func testSendAfterClose(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, _, cleanup := factory(t)
	defer cleanup()

	cleanup()

	err := client.Send(context.Background(), []byte("after close"))
	if err == nil {
		t.Fatal("expected error when sending after close")
	}
}

// testReceiveOwnsBuffer 锁定 Receive 的**缓冲所有权契约**：每次返回的 []byte 归调用方，
// 实现不得跨 Receive 复用。mux 接收路径用 DecodeFrameView 零拷贝（payload 是 raw 的子切片），
// 若某个传输复用读缓冲，已交付给应用的 payload 会被后续帧静默覆盖。
func testReceiveOwnsBuffer(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first := bytes.Repeat([]byte("A"), 1024)
	second := bytes.Repeat([]byte("B"), 1024)
	if err := client.Send(ctx, first); err != nil {
		t.Fatal(err)
	}
	got1, rerr := server.Receive(ctx)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if err := client.Send(ctx, second); err != nil {
		t.Fatal(err)
	}
	got2, rerr := server.Receive(ctx)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !bytes.Equal(got1, first) {
		t.Fatal("第二次 Receive 后首个返回缓冲被修改——传输复用了读缓冲，违反所有权契约（mux 零拷贝解码依赖此契约）")
	}
	if !bytes.Equal(got2, second) {
		t.Fatalf("第二条消息内容不符: got %x...", got2[:min(8, len(got2))])
	}
}

// testSendDoesNotRetain 锁定 Send 的**所有权契约**：返回 nil 后实现不得再引用 msg。
// mux 发送后立即把帧缓冲归还 framePool 并可能被后续帧覆写；异步传输若未拷贝，
// 对端会收到被改写的消息（静默数据损坏）。
func testSendDoesNotRetain(t *testing.T, factory ConnFactory) {
	t.Helper()
	t.Parallel()
	client, server, cleanup := factory(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	original := bytes.Repeat([]byte("A"), 1024)
	msg := append([]byte(nil), original...)
	if err := client.Send(ctx, msg); err != nil {
		t.Fatal(err)
	}
	// Send 返回后按契约复用调用方缓冲（模拟 mux 归还 framePool 后被覆写）。
	for i := range msg {
		msg[i] = 'B'
	}
	got, err := server.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("Send 返回后仍引用调用方缓冲（异步路径未拷贝）：收到 %x...，期望全 A", got[:min(8, len(got))])
	}
}
