// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"io"
	"net"
	"testing"
)

// StartEchoServer 起一个**回环 TCP echo 服务**（把收到的字节原样写回），返回其地址。
//
// 关闭由 `t.Cleanup` 负责；每个连接一个 goroutine，accept 失败即退出。
//
// 为什么收敛（2026-12-09）：这段 15 行构造在 7 个测试包里各写一份、名字各不相同
// （`startEcho` / `startLocalEcho` / `startEchoBackend` / `startTestEchoServer` /
// `startEchoService` / `startE2EEchoBackend` / `startEchoServer`），机械扫描相似度 0.95+。
// 它承载三条隐含约定，复制时最容易漏：
//   - **只绑 127.0.0.1**（AGENTS 硬规则：禁止 0.0.0.0 / localhost，Windows 会弹防火墙）；
//   - 端口用 `:0` 让内核分配（避免并行用例抢端口）；
//   - accept 失败必须**直接 return**（Cleanup 关 listener 后 goroutine 要能退出，否则 -race 报泄漏）。
//
// 需要 listener 而非地址的调用方用 `StartEchoListener`。
func StartEchoServer(t *testing.T) string {
	t.Helper()
	return StartEchoListener(t).Addr().String()
}

// StartEchoListener 同 `StartEchoServer`，但返回 listener（调用方要自己读 Addr 或做端口探测）。
func StartEchoListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听回环 echo 服务: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(cc net.Conn) {
				defer func() { _ = cc.Close() }()
				_, _ = io.Copy(cc, cc)
			}(c)
		}
	}()
	return ln
}
