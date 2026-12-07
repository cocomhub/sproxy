// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package netutil

// dial_test.go 钉住直连拨号的语义（2026-12-05 由 10 处副本收敛为唯一实现）：
// 尊重 ctx（取消立即返回）、不吞错（返回底层错误）、成功时连接可用。

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestDialDirect_Success(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan struct{}, 1)
	go func() {
		c, aerr := ln.Accept()
		if aerr == nil {
			accepted <- struct{}{}
			_ = c.Close()
		}
	}()

	conn, err := DialDirect(context.Background(), ln.Addr().String())
	if err != nil {
		t.Fatalf("DialDirect: %v", err)
	}
	_ = conn.Close()
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("服务端应接受连接")
	}
}

func TestDialDirect_ContextCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DialDirect(ctx, "127.0.0.1:1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的 ctx 必须返回 context.Canceled, got %v", err)
	}
}

// TestDialDirect_RefusedPropagates 锁「不吞错」：连接被拒必须原样上抛（不得伪装成超时）。
func TestDialDirect_RefusedPropagates(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // 关闭后该端口拒绝连接
	if _, derr := DialDirect(context.Background(), addr); derr == nil {
		t.Fatal("连接被拒必须返回错误")
	}
}
