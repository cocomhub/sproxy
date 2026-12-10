// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// TestStartEchoServer 钉住契约：**回环地址**、收到的字节原样写回。
func TestStartEchoServer(t *testing.T) {
	t.Parallel()
	addr := StartEchoServer(t)
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("地址非法: %v", err)
	}
	if host != "127.0.0.1" {
		t.Fatalf("必须只绑 127.0.0.1，got %q", host)
	}

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	const payload = "ping-echo"
	if _, werr := conn.Write([]byte(payload)); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	buf := make([]byte, len(payload))
	if _, rerr := io.ReadFull(conn, buf); rerr != nil {
		t.Fatalf("ReadFull: %v", rerr)
	}
	if strings.TrimSpace(string(buf)) != payload {
		t.Fatalf("echo 内容 = %q，want %q", buf, payload)
	}
}
