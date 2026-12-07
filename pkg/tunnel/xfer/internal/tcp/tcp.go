// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package tcp 提供基于 TCP 的 xfer.Conn 传输层实现。
//
// 使用标准 net 库，采用 4 字节大端长度前缀帧定界，
// 将 TCP 字节流包装为 xfer.Conn 消息接口。
// 在 init() 中自动注册到 xfer 全局注册表，名字为 "tcp"。
package tcp

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/iostream"
	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
)

func init() {
	xfer.Register(&xfer.Transport{
		Name:   "tcp",
		Dial:   Dial,
		Listen: Listen,
	})
}

// tcpConn 将 net.Conn 包装为 xfer.Conn，使用 4B 长度前缀帧定界。
type tcpConn struct {
	conn net.Conn
	mu   sync.Mutex // 保护 Send 的并发写入
	// closed 用原子标记：Receive 在阻塞读前无锁检查、Close 在任意时刻调用，
	// 普通 bool + 锁会引入「Receive 无锁读 / Close 有锁写」的数据竞争。
	closed atomic.Bool
}

// tcpStats 是包级连接级统计（roadmap 6.x P1 传输层指标）：所有 tcpConn
// 实例共享（xfer.Conn 消息计数 + 字节计数），/metrics 聚合输出。
// 计数只增不减（counter 语义）；无锁原子。
var tcpStats struct {
	connsOpened  atomic.Int64
	connsClosed  atomic.Int64
	messagesSent atomic.Int64
	messagesRecv atomic.Int64
	bytesSent    atomic.Int64
	bytesRecv    atomic.Int64
}

// TCPMetrics 是 tcpConn 连接级统计快照（MetricsHandler 读取）。
type TCPMetrics struct {
	ConnsOpened  int64
	ConnsClosed  int64
	MessagesSent int64
	MessagesRecv int64
	BytesSent    int64
	BytesRecv    int64
}

// Metrics 返回包级连接统计快照（幂等读；计数只增）。
func Metrics() TCPMetrics {
	return TCPMetrics{
		ConnsOpened:  tcpStats.connsOpened.Load(),
		ConnsClosed:  tcpStats.connsClosed.Load(),
		MessagesSent: tcpStats.messagesSent.Load(),
		MessagesRecv: tcpStats.messagesRecv.Load(),
		BytesSent:    tcpStats.bytesSent.Load(),
		BytesRecv:    tcpStats.bytesRecv.Load(),
	}
}

// FromNetConn 把一个已建立的 net.Conn 包装为 xfer.Conn（4B 大端长度前缀帧定界）。
// 复用 tcpConn 的全部语义：Send 并发锁 + 写超时兜底（**无长度校验**）、Receive 逐帧读
// 与超长拒收（单条上限 maxMessageBytes(1 MiB)，**仅接收侧强制**）、Close 幂等。
//
// 用途（Y 一期 AD-6）：mesh 数据面（webrtc 直连 / hub 中继）交付的是字节流 net.Conn，
// 上层 mux 需要消息语义的 xfer.Conn。
//
// 调用方注意：包装后由返回的 Conn 独占该 net.Conn 的读写与生命周期
// （Close 会关闭底层连接）；不要再直接读写原 conn。
func FromNetConn(conn net.Conn) xfer.Conn {
	tcpStats.connsOpened.Add(1)
	return &tcpConn{conn: conn}
}

// maxMessageBytes 是单条 TCP 消息的最大字节数（与 WS 传输对齐，1 MiB）。
// mux 帧（8B 头 + 最多 64 KiB 负载）与 relay 注册/拨号帧均远小于此值；
// 上限用于防止恶意超大长度前缀触发巨型分配（hub 裸 TCP 中继的 DoS 面）。
const maxMessageBytes = 1 << 20

// writeTimeout 是 Send 单次写出的硬超时（对端停止读取时 TCP 写缓冲满，Write 会
// 永久阻塞）。与 WS 传输的 writeTimeout（60s）对齐：远大于 mux 心跳周期（30s
// ping / 90s 超时）与 1 MiB 单条消息在慢链路上的传输时间。ctx 有 deadline 时优先
// 用 ctx deadline；无 deadline（如 mux writeLoop）时用此硬超时兜底，防注册 ACK 等
// 关键帧写入永久占住 hub 连接槽与 goroutine。
const writeTimeout = 60 * time.Second

// 只对小帧（meta/1 KiB 级 body/close 帧）走单次写：syscall 占主导、copy 便宜；
// 64 KiB 大帧仍走两次 WriteFull，避免每帧 64 KiB 拷贝与额外池缓冲。
const sendBufPoolMax = 4<<10 + 64

var sendBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, sendBufPoolMax)
		return &b
	},
}

func putSendBuf(b []byte) { sendBufPool.Put(&b) }

// Send 发送一条消息：4B 大端长度前缀 + 消息体。
func (c *tcpConn) Send(ctx context.Context, msg []byte) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed.Load() {
		return xfer.ErrConnClosed
	}

	// 写 deadline：ctx deadline 优先，无 deadline 用 writeTimeout 硬超时兜底。
	if err := c.conn.SetWriteDeadline(writeDeadlineFrom(ctx)); err != nil {
		return fmt.Errorf("tcp send set deadline: %w", err)
	}
	defer func() { _ = c.conn.SetWriteDeadline(time.Time{}) }()

	// 常规 mux 帧（≤ sendBufPoolMax）把 4B 前缀与 payload 合并进**池化缓冲**，一次
	// WriteFull：把每帧 2 次 syscall 降为 1 次（trace：syscall 时间 83% 在 WriteFull；
	// 32 并发隧道请求吞吐 +35–40%）。池复用避免 #1719 当时拒绝的「每帧 4+len 分配」。
	// 超阈值消息（少见，如 1 MiB 大消息）仍走原来的两次 WriteFull，避免大拷贝。
	need := 4 + len(msg)
	if need > sendBufPoolMax {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(msg)))
		if err := iostream.WriteFull(c.conn, lenBuf[:]); err != nil {
			_ = c.Close()
			return fmt.Errorf("tcp send: %w", err)
		}
		if err := iostream.WriteFull(c.conn, msg); err != nil {
			_ = c.Close()
			return fmt.Errorf("tcp send: %w", err)
		}
		tcpStats.messagesSent.Add(1)
		tcpStats.bytesSent.Add(int64(len(msg)))
		return nil
	}
	bp, ok := sendBufPool.Get().(*[]byte)
	if !ok || bp == nil {
		nb := make([]byte, need)
		bp = &nb
	}
	if cap(*bp) < need {
		*bp = make([]byte, need)
	}
	buf := (*bp)[:need]
	binary.BigEndian.PutUint32(buf[:4], uint32(len(msg)))
	copy(buf[4:], msg)
	werr := iostream.WriteFull(c.conn, buf)
	putSendBuf(buf)
	if werr != nil {
		_ = c.Close()
		return fmt.Errorf("tcp send: %w", werr)
	}
	tcpStats.messagesSent.Add(1)
	tcpStats.bytesSent.Add(int64(len(msg)))
	return nil
}

// writeDeadlineFrom 返回 Send 的写截止时间：ctx deadline 优先；无 deadline 时
// 用 writeTimeout 硬超时兜底（防 peer 停读导致写永久阻塞）。
func writeDeadlineFrom(ctx context.Context) time.Time {
	if dl, ok := ctx.Deadline(); ok {
		return dl
	}
	return time.Now().Add(writeTimeout)
}

// Receive 阻塞接收一条消息：先读 4B 长度前缀，再读消息体。
//
// ctx deadline 映射为 socket 读 deadline：
//   - 有 deadline（如 hub 注册帧 10s 超时）时读在超时后返回 *net.OpError Timeout，
//     让上层按超时处理——否则「对端连接后不发数据」会永久占住连接槽与 goroutine
//     （hub 裸 TCP 中继的 DoS 面）；
//   - 无 deadline（如 mux readLoop 的 cancel-only ctx）时保持阻塞读，由 conn.Close()
//     解除阻塞（mux.Close 同时调用 conn.Close，与既有收尾路径一致）。
//
// 单条消息上限 maxMessageBytes：超过返回错误（防恶意超大长度前缀触发巨型分配）。
func (c *tcpConn) Receive(ctx context.Context) ([]byte, error) {
	msgLen, err := c.recvPrefix(ctx)
	if err != nil {
		return nil, err
	}
	msg := make([]byte, msgLen)
	if rerr := c.readBody(ctx, msg); rerr != nil {
		return nil, rerr
	}
	tcpStats.messagesRecv.Add(1)
	tcpStats.bytesRecv.Add(int64(msgLen))
	return msg, nil
}

// ReceiveInto 实现 xfer.ReceiveIntoer：把一条消息读入调用方缓冲（零分配收帧）。
// 缓冲不足时**不截断**：关闭连接并返回 xfer.ErrReceiveBufferTooSmall（未读 body 会破坏
// 后续帧边界，不能继续复用连接）。
func (c *tcpConn) ReceiveInto(ctx context.Context, dst []byte) (int, error) {
	msgLen, err := c.recvPrefix(ctx)
	if err != nil {
		return 0, err
	}
	if msgLen > len(dst) {
		c.failConn()
		return 0, fmt.Errorf("tcp recv: dst too small: %d < %d: %w", len(dst), msgLen, xfer.ErrReceiveBufferTooSmall)
	}
	if rerr := c.readBody(ctx, dst[:msgLen]); rerr != nil {
		return 0, rerr
	}
	tcpStats.messagesRecv.Add(1)
	tcpStats.bytesRecv.Add(int64(msgLen))
	return msgLen, nil
}

// recvPrefix 读 4B 长度前缀并做协议破坏判定（超长/半读 ⇒ fail-close）。
func (c *tcpConn) recvPrefix(ctx context.Context) (int, error) {
	if c.closed.Load() {
		return 0, xfer.ErrConnClosed
	}
	// 读长度前缀：受 ctx deadline 约束
	if err := c.conn.SetReadDeadline(readDeadlineFrom(ctx)); err != nil {
		return 0, fmt.Errorf("tcp recv set deadline: %w", err)
	}
	var lenBuf [4]byte
	n, err := io.ReadFull(c.conn, lenBuf[:])
	if err != nil {
		if n > 0 {
			// 部分读取长度前缀：流已错位（残余字节会被后续帧解析误读），必须关闭连接。
			c.failConn()
		}
		_ = c.conn.SetReadDeadline(time.Time{})
		return 0, fmt.Errorf("tcp recv length: %w", err)
	}
	msgLen := binary.BigEndian.Uint32(lenBuf[:])
	if msgLen > maxMessageBytes {
		// 超大长度前缀：帧协议破坏，必须关闭连接（否则未读的 body 字节会破坏后续帧
		// 对齐，mux readLoop 会把它当瞬时错误重试，读入垃圾帧）。返回 ErrConnClosed
		// 包装错误，让 mux readLoop 经 errors.Is 判终态干净退出。
		c.failConn()
		return 0, fmt.Errorf("tcp recv: message too large: %d bytes (max %d): %w", msgLen, maxMessageBytes, xfer.ErrConnClosed)
	}
	return int(msgLen), nil
}

// readBody 读取一条消息体到 dst（长度已由前缀确定）。失败即 fail-close（流错位）。
func (c *tcpConn) readBody(ctx context.Context, dst []byte) error {
	// 读消息体：前缀可能跨 ctx deadline 边界，重新应用 deadline
	if err := c.conn.SetReadDeadline(readDeadlineFrom(ctx)); err != nil {
		return fmt.Errorf("tcp recv set deadline: %w", err)
	}
	if _, err := io.ReadFull(c.conn, dst); err != nil {
		// body 读取失败（长度前缀已消费）：流错位，必须关闭连接。
		c.failConn()
		_ = c.conn.SetReadDeadline(time.Time{})
		return fmt.Errorf("tcp recv body: %w", err)
	}
	// 清除读 deadline：长连接数据面（mux 心跳/中继泵送）不受残留 deadline 影响。
	_ = c.conn.SetReadDeadline(time.Time{})
	return nil
}

// failConn 原子标记连接已关闭并关闭底层 socket（幂等）。
// 帧协议破坏（超长/错位读）时调用，确保后续 Send/Receive 立即返回 ErrConnClosed，
// 且阻塞中的读/写被解除。
func (c *tcpConn) failConn() {
	if c.closed.Swap(true) {
		return
	}
	_ = c.conn.Close()
}

// readDeadlineFrom 返回 ctx deadline 对应的读截止时间；无 deadline 时返回零值
// （net.Conn.SetReadDeadline 零值表示不设限）。
func readDeadlineFrom(ctx context.Context) time.Time {
	if dl, ok := ctx.Deadline(); ok {
		return dl
	}
	return time.Time{}
}

// Close 关闭 TCP 连接。
func (c *tcpConn) Close() error {
	if c.closed.Swap(true) {
		return nil // 已关闭（幂等）
	}
	tcpStats.connsClosed.Add(1)
	return c.conn.Close()
}

// TcpListener 实现 xfer.Listener，基于 net.Listener。
type TcpListener struct {
	ln        net.Listener
	closeCh   chan struct{}
	closeOnce sync.Once
}

// Addr 返回监听器的网络地址。
func (l *TcpListener) Addr() net.Addr {
	return l.ln.Addr()
}

// Accept 阻塞等待一个新的 TCP 连接。
func (l *TcpListener) Accept(ctx context.Context) (xfer.Conn, error) {
	connCh := make(chan net.Conn, 1)
	errCh := make(chan error, 1)

	go func() {
		c, err := l.ln.Accept()
		if err != nil {
			errCh <- err
			return
		}
		// 与 WS HandlerNode.AddToMux 的收尾对齐：监听器已关闭（ctx 取消后的窗口）时
		// 丢弃该连接，防「accept goroutine 送出的 conn 无人读取、永不关闭」的 FD 泄漏。
		select {
		case connCh <- c:
		case <-l.closeCh:
			_ = c.Close()
		}
	}()

	select {
	case c := <-connCh:
		return &tcpConn{conn: c}, nil
	case err := <-errCh:
		return nil, fmt.Errorf("tcp accept: %w", err)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.closeCh:
		return nil, xfer.ErrConnClosed
	}
}

// Close 关闭监听器。可安全多次调用。
func (l *TcpListener) Close() error {
	l.closeOnce.Do(func() {
		close(l.closeCh)
	})
	return l.ln.Close()
}

// Dial 创建到 TCP 服务器的连接。
// addr 格式：host:port（如 "localhost:9000"）。
func Dial(ctx context.Context, addr string) (xfer.Conn, error) {
	conn, err := netutil.DialDirect(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("tcp dial: %w", err)
	}
	return &tcpConn{conn: conn}, nil
}

// Listen 在指定地址启动 TCP 监听。
// addr 格式：:port（如 ":9000"）。
func Listen(_ context.Context, addr string) (xfer.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcp listen: %w", err)
	}
	return &TcpListener{
		ln:      ln,
		closeCh: make(chan struct{}),
	}, nil
}
