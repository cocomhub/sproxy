// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package xfer

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// Conn 是双向保序消息连接。
//
// 设计要点：
//   - Send(ctx, msg) 发送一条消息，远端 Receive 返回相同的 msg 内容
//   - 每条消息是独立的 []byte，消息边界由实现保证，上层无需定界
//   - 未使用 net.Conn 是因为它面向字节流而非消息，
//     且缺少 context.Context 支持（取消/超时需要额外包装）
//   - 单条消息大小上限由实现定义（如 WebSocket 为 1 MiB）：超出上限时
//     对端返回错误并可能断开连接，上层应避免发送超限消息
//
// 典型实现：
//   - WebSocket：原生消息协议，直接映射
//   - gRPC 双向流：Send/Recv 原生消息
//   - HTTP POST：一次 Send+Receive 包装为一次 HTTP 往返
//   - TCP：需要额外帧定界包装
type Conn interface {
	// Send 发送一条消息。ctx 用于超时和取消。
	//
	// 注意：返回 nil 仅表示消息已被连接接受（入队/写出由实现决定）。部分传输
	// （如 WebSocket）异步缓冲，Send 返回后消息可能尚未写出到对端；需要确认
	// 对端已收到的关键帧应断言 xfer.Flusher 并调用 Flush。具体是否缓冲由各
	// 实现的文档说明。
	//
	// **所有权契约**：返回 nil 后实现**不得**再引用 msg——调用方可能立即复用/归还
	// 池化缓冲（如 mux 的 framePool）；异步实现必须在返回前拷贝消息。xfertest 的
	// SendDoesNotRetain 对每个传输锁定该契约。
	Send(ctx context.Context, msg []byte) error

	// Receive 阻塞接收一条消息。ctx 用于超时和取消。
	//
	// **所有权契约**：返回的 []byte 归**调用方**所有；实现**不得**在下一次
	// Receive（或 Send/Close）中复用/修改该缓冲——上层 mux 会保留 payload 子切片
	// 直到应用消费（零拷贝解码，DecodeFrameView）。xfertest 的 ReceiveOwnsBuffer
	// 对每个传输锁定该契约。
	Receive(ctx context.Context) ([]byte, error)

	// Close 关闭连接。关闭后 Send/Receive 应返回 ErrConnClosed。
	io.Closer
}

// ErrReceiveBufferTooSmall 是 ReceiveInto 的目标缓冲不足错误。
// 实现**不得**截断消息：无法完整放入 dst 时必须返回该错误（并关闭连接，
// 因为未读的 body 会破坏后续帧边界）。
var ErrReceiveBufferTooSmall = errors.New("xfer: receive buffer too small")

// ReceiveIntoer 是可选能力：把下一条消息读入调用方缓冲 dst，返回字节数 n（n ≤ len(dst)）。
//
// 语义与 Receive 完全一致（消息边界、ctx、错误），差别只在缓冲所有权：
//   - 实现**不得**保留 dst；返回后调用方可立即复用（下一次 ReceiveInto 覆盖它）；
//   - 实现**不得**写入 dst 之外；消息放不下时返回 ErrReceiveBufferTooSmall（不截断）。
//
// 用途：mux 读循环用固定缓冲接收帧，消除每帧一次 `make([]byte, n)`（见
// docs/designs/2026-12-05-transport-receive-buffer-pool.md）。未实现该能力的传输
// 继续走 Receive，行为不变（fail-open）。
type ReceiveIntoer interface {
	ReceiveInto(ctx context.Context, dst []byte) (int, error)
}

// AssertReceiveInto 断言连接实现 ReceiveIntoer；未实现返回 nil（调用方回退 Receive）。
func AssertReceiveInto(c Conn) ReceiveIntoer {
	if ri, ok := c.(ReceiveIntoer); ok {
		return ri
	}
	return nil
}

// Flusher 是可选接口：实现该接口的连接可确保之前 Send 的消息已真正写出。
// 某些传输（如 WebSocket 的异步发送通道）在 Close 前若不 Flush，排队中的
// 关键帧会被 Close 掐掉，导致对端只收到 EOF。发送方需要在关闭前保证对端
// 收到某条消息时，可断言 conn.(xfer.Flusher) 后调用。
type Flusher interface {
	// Flush 等待队列中所有已 Send 的消息真正写出，并返回写结果。
	//
	// 注意："已全部写出"的保证仅适用于单发送者（Flush 前无并发 Send）。
	// 并发发送下存在 ack 窗口：Flush 判定队列空与另一 goroutine 入队之间，
	// 返回时该消息可能尚未写出。并发发送者需自行同步。
	Flush(ctx context.Context) error
}

// Listener 接受来自远端的连接（Hub/Server 端使用）。
type Listener interface {
	// Accept 阻塞等待一个新的 Conn 连接。
	Accept(ctx context.Context) (Conn, error)

	// Close 关闭监听器。
	io.Closer
}

// Transport 是传输层实现的注册单元。
type Transport struct {
	// Name 是传输层的唯一标识，用于注册表和配置引用。
	// 约定使用小写简称：如 "http"、"ws"、"grpc"、"quic"。
	Name string

	// Dial 创建一个到远端的新连接（客户端/Node 端使用）。
	Dial func(ctx context.Context, addr string) (Conn, error)

	// Listen 开始监听，返回 Listener（服务端/Hub 端使用）。
	Listen func(ctx context.Context, addr string) (Listener, error)
}

// ErrConnClosed 是连接关闭后 Send/Receive 应返回的错误。
var ErrConnClosed = fmt.Errorf("xfer: connection closed")

// ErrNoTransport 是找不到传输层时返回的错误（内置兜底使用）。
var ErrNoTransport = fmt.Errorf("xfer: no transport registered")
