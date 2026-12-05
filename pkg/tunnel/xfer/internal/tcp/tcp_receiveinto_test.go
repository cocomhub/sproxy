// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tcp

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
)

// TestReceiveInto_ReadsMessageAndRespectsBuffer 锁定 ReceiveInto 可选能力：
// 读到调用方缓冲、返回长度正确；缓冲不足时**不截断**（返回 ErrReceiveBufferTooSmall 并关连接）。
func TestReceiveInto_ReadsMessageAndRespectsBuffer(t *testing.T) {
	t.Parallel()
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	sc := FromNetConn(server)
	cc := FromNetConn(client)

	ri := xfer.AssertReceiveInto(sc)
	if ri == nil {
		t.Fatal("tcpConn 未实现 xfer.ReceiveIntoer")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	payload := []byte("hello-receive-into")
	sendErr := make(chan error, 1)
	go func() { sendErr <- cc.Send(ctx, payload) }()

	dst := make([]byte, 64)
	n, err := ri.ReceiveInto(ctx, dst)
	if err != nil {
		t.Fatalf("ReceiveInto: %v", err)
	}
	if n != len(payload) || string(dst[:n]) != string(payload) {
		t.Fatalf("got n=%d %q, want %q", n, dst[:n], payload)
	}
	if err := <-sendErr; err != nil {
		t.Fatalf("Send: %v", err)
	}

	// 缓冲不足：必须返回 ErrReceiveBufferTooSmall（不截断），并标记连接关闭。
	go func() { _ = cc.Send(ctx, []byte("0123456789")) }()
	dstSmall := make([]byte, 4)
	if _, rerr := ri.ReceiveInto(ctx, dstSmall); !errors.Is(rerr, xfer.ErrReceiveBufferTooSmall) {
		t.Fatalf("ReceiveInto(small) err = %v, want ErrReceiveBufferTooSmall", rerr)
	}
}
