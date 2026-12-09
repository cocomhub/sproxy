// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package xfertest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
)

// ReceiveIntoNext 为「下一轮读」准备一个已投递 payload 的连接。
//
// 真实对端（tcp/quic/ws）用 goroutine 在对端 Send 后返回本地端；脚本化连接
// （webrtc）构造一帧后返回。cleanup 可为 nil。
type ReceiveIntoNext func(t *testing.T, payload []byte) (receiver xfer.Conn, cleanup func())

// ReceiveIntoSuite 是 `xfer.ReceiveIntoer` 的**跨传输一致性套件**。
//
// 为什么要有它（2026-12-09 收敛）：tcp / ws / quic / webrtc 四个传输此前各写了一份
// 几乎逐字相同的 `Test*ReceiveInto`（quic ↔ ws 相似度 0.85），断言同一件事：
//
//	① 实现必须存在（AssertReceiveInto 非 nil）；
//	② 读到调用方缓冲，返回长度 = 消息长度，内容逐字节相等；
//	③ dst 太小 ⇒ **不截断**，返回 ErrReceiveBufferTooSmall。
//
// 四份副本的实际风险不是「代码丑」，而是**新传输漏写**：临时加一个传输时只跑 ConnSuite，
// 不会知道还有 ReceiveInto 这条可选能力需要锁。收敛到这里后，新传输只要接一行。
func ReceiveIntoSuite(t *testing.T, next ReceiveIntoNext) {
	t.Helper()

	t.Run("ReadsIntoCallerBuffer", func(t *testing.T) {
		payload := []byte("hello-receive-into")
		rcv, cleanup := next(t, payload)
		if cleanup != nil {
			defer cleanup()
		}
		ri := xfer.AssertReceiveInto(rcv)
		if ri == nil {
			t.Fatal("传输未实现 xfer.ReceiveIntoer（可选能力漏实现 = 静默退化为整块分配）")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		dst := make([]byte, 64)
		n, err := ri.ReceiveInto(ctx, dst)
		if err != nil {
			t.Fatalf("ReceiveInto: %v", err)
		}
		if n != len(payload) || string(dst[:n]) != string(payload) {
			t.Fatalf("got n=%d %q, want %q", n, dst[:n], payload)
		}
	})

	t.Run("SmallBufferNotTruncated", func(t *testing.T) {
		payload := []byte("0123456789") // 10 字节
		rcv, cleanup := next(t, payload)
		if cleanup != nil {
			defer cleanup()
		}
		ri := xfer.AssertReceiveInto(rcv)
		if ri == nil {
			t.Fatal("传输未实现 xfer.ReceiveIntoer")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		// dst 4 < 10 ⇒ 必须报错且**不截断**（截断会让上层把半个消息当完整消息）。
		if _, err := ri.ReceiveInto(ctx, make([]byte, 4)); !errors.Is(err, xfer.ErrReceiveBufferTooSmall) {
			t.Fatalf("ReceiveInto(small) err = %v, want ErrReceiveBufferTooSmall", err)
		}
	})
}

// ReceiveIntoPairNext 是「两连接对端」形态的现成 next：起一个 goroutine 在对端 Send，
// 返回本地端。cleanup 关闭两端。
//
// 用法：`xfertest.ReceiveIntoSuite(t, xfertest.ReceiveIntoPairNext(client, server))`。
func ReceiveIntoPairNext(sender, receiver xfer.Conn) ReceiveIntoNext {
	return func(t *testing.T, payload []byte) (xfer.Conn, func()) {
		t.Helper()
		sendErr := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
			defer cancel()
			sendErr <- sender.Send(ctx, payload)
		}()
		// 读侧成功即说明消息已投递；这里不阻塞等 sendErr（部分传输 Send 会阻塞到对端读）。
		t.Cleanup(func() {
			select {
			case err := <-sendErr:
				if err != nil {
					t.Logf("对端 Send 返回: %v", err)
				}
			default:
			}
		})
		return receiver, nil
	}
}
