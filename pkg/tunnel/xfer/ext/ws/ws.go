// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package ws 提供基于 WebSocket 的 xfer.Conn 传输层实现。
//
// 使用 coder/websocket 库，将 WebSocket 连接包装为 xfer.Conn 接口。
// 在 init() 中自动注册到 xfer.TransportRegistry。
package ws

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
	"github.com/coder/websocket"
)

func init() {
	xfer.Register(&xfer.Transport{
		Name:   "ws",
		Dial:   Dial,
		Listen: Listen,
	})
}

// wsStats 是包级连接级统计（roadmap 6.x P1 传输层指标）：所有 wsConn
// 实例共享（消息计数 + 字节计数），/metrics 聚合输出（同 TCP 模式）。
// 计数只增不减（counter 语义）；无锁原子。
var wsStats struct {
	connsOpened  atomic.Int64
	connsClosed  atomic.Int64
	messagesSent atomic.Int64
	messagesRecv atomic.Int64
	bytesSent    atomic.Int64
	bytesRecv    atomic.Int64
}

// WSMetrics 是 wsConn 连接级统计快照。
type WSMetrics struct {
	ConnsOpened  int64
	ConnsClosed  int64
	MessagesSent int64
	MessagesRecv int64
	BytesSent    int64
	BytesRecv    int64
}

// Metrics 返回包级连接统计快照（幂等读；计数只增）。
func Metrics() WSMetrics {
	return WSMetrics{
		ConnsOpened:  wsStats.connsOpened.Load(),
		ConnsClosed:  wsStats.connsClosed.Load(),
		MessagesSent: wsStats.messagesSent.Load(),
		MessagesRecv: wsStats.messagesRecv.Load(),
		BytesSent:    wsStats.bytesSent.Load(),
		BytesRecv:    wsStats.bytesRecv.Load(),
	}
}

// wsConn 将 *websocket.Conn 包装为 xfer.Conn。
// 使用 buffered channel + 后台发送 goroutine 提供发送背压。
// Send 采用两级检查：发送前先检查关闭/取消状态，入 channel 后再次验证，
// 解决 select 非确定性导致的 ContextCancellation/CloseWhileBlocking 竞态。
type wsConn struct {
	conn    *websocket.Conn
	sendCh  chan []byte
	flushCh chan chan error
	closeCh chan struct{}
	wg      sync.WaitGroup
	mu      sync.Mutex
	closed  bool
}

func newWSConn(conn *websocket.Conn) *wsConn {
	c := &wsConn{
		conn:    conn,
		sendCh:  make(chan []byte, 256),
		flushCh: make(chan chan error, 8),
		closeCh: make(chan struct{}),
	}
	// 单条消息上限只在构造时设置一次（coder 内部对上限 +1，见 maxMessageBytes 注释）。
	c.conn.SetReadLimit(maxMessageBytes)
	c.wg.Add(1)
	go c.sendLoop()
	return c
}

func (c *wsConn) sendLoop() {
	defer c.wg.Done()
	for {
		select {
		case msg := <-c.sendCh:
			if err := c.writeMessage(msg); err != nil {
				// 写失败：回给所有等待中的 flush，广播关闭态，然后退出。
				c.failLoop(err)
				return
			}
		case fl := <-c.flushCh:
			if !c.drainAndAck(fl) {
				return
			}
		case <-c.closeCh:
			return
		}
	}
}

// writeMessage 用带超时的 ctx 写出消息：对端停读时 TCP 写缓冲满，coder/websocket
// 会在超时后关闭整条连接，避免 Write 永久阻塞（见 writeTimeout 注释）。
func (c *wsConn) writeMessage(msg []byte) error {
	wctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageBinary, msg)
}

// drainAndAck 应答 Flush 前先清空已排队的消息（通道 FIFO 保证先于 Flush 调用的
// Send 都已入 sendCh），确认对端确实已收到这些帧；返回 false 表示写失败需退出。
func (c *wsConn) drainAndAck(fl chan error) bool {
	for {
		select {
		case msg := <-c.sendCh:
			if err := c.writeMessage(msg); err != nil {
				fl <- err
				c.failLoop(err)
				return false
			}
		default:
			fl <- nil
			return true
		}
	}
}

// failLoop 是 sendLoop 写失败后的统一退出路径：先原子标记连接已关闭（P1-14：
// 让 Send 入队后复检 closed 能立即拒绝新入队，不再有"failLoop 到 close(closeCh)
// 之间假成功"的窗口），再把错误回给所有排队中的 Flush，最后广播 closeCh（仅
// 首个完成者 close，幂等）。这样后续 Send/Flush 立即返回错误，不再假成功或悬挂。
func (c *wsConn) failLoop(err error) {
	first := c.markClosed()
	c.failPendingFlushes(err)
	if first {
		close(c.closeCh)
	}
}

// failPendingFlushes 把错误回给所有排队中的 Flush 调用。
// 退出 sendLoop 的动作由调用方 failLoop 完成。
func (c *wsConn) failPendingFlushes(err error) {
	for {
		select {
		case fl := <-c.flushCh:
			fl <- err
		default:
			return
		}
	}
}

// markClosed 原子地标记连接已关闭。返回 true 表示本次调用是首个完成关闭动作的
// （调用方应 close(c.closeCh)）；返回 false 表示已被其他路径关闭，不应重复 close。
func (c *wsConn) markClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.closed = true
	return true
}

// Send 发送一条二进制消息。关闭后返回 ErrConnClosed。
// 两级检查：第一步非阻塞检查 closeCh/ctx.Done() 过滤已关闭/已取消场景；
// 第二步阻塞 select 仅在 sendCh 满时等待 closeCh 或 ctx.Done()。
// 注意：Send 只保证入队，不保证已写出到 socket。需要确保对端收到后再继续
// （或关闭）的关键帧（如注册 REG_ERR），必须随后调用 Flush。
func (c *wsConn) Send(ctx context.Context, msg []byte) error {
	wsStats.messagesSent.Add(1)
	wsStats.bytesSent.Add(int64(len(msg)))
	// 第一步：非阻塞前置检查——如果已关闭或 context 已取消，立即返回。
	// 此步骤消除 select 非确定性：ctx 已取消时一定返回错误而非入 channel。
	select {
	case <-c.closeCh:
		return xfer.ErrConnClosed
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	cp := make([]byte, len(msg))
	copy(cp, msg)

	// 第二步：阻塞发送到 channel，同时监听 closeCh 和 ctx.Done()。
	select {
	case c.sendCh <- cp:
		// P1-14：入队后复检 closed——sendLoop 写失败后 failLoop 会先置 closed 再
		// close(closeCh)，若入队与置位并发（前置 closeCh 检查尚未命中），消息将留在
		// sendCh 永不写出。复检保证连接已失效时 Send 返回错误而非假成功（"Send 返回
		// nil = 已接受"契约不被静默破坏）。注：入队后、写失败前就返回 nil 的消息属
		// 在途丢失（连接失败固有语义），不在本复检范围内。
		c.mu.Lock()
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return xfer.ErrConnClosed
		}
		return nil
	case <-c.closeCh:
		return xfer.ErrConnClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Flush 等待 sendLoop 把队列中所有已 Send 的消息真正写出到 WebSocket，
// 并返回写结果。用于确保对端收到后再继续（或关闭）的关键帧。
// 若底层写失败，返回该错误；连接已关闭或 ctx 取消则返回对应错误。
//
// 注意："已全部写出"的保证仅适用于单发送者（Flush 前无其他并发 Send）。
// 并发发送下，Flush 判定队列空与另一 goroutine 入队之间存在窗口，返回时
// 该消息可能尚未写出——并发发送者需自行同步，Flush 不提供跨发送者保证。
func (c *wsConn) Flush(ctx context.Context) error {
	fl := make(chan error, 1)
	select {
	case c.flushCh <- fl:
	case <-c.closeCh:
		return xfer.ErrConnClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-fl:
		return err
	case <-c.closeCh:
		return xfer.ErrConnClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Receive 阻塞接收一条二进制消息。
// 单条消息上限 maxMessageBytes，防恶意超大消息耗尽内存。
func (c *wsConn) Receive(ctx context.Context) ([]byte, error) {
	_, msg, err := c.conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	wsStats.messagesRecv.Add(1)
	wsStats.bytesRecv.Add(int64(len(msg)))
	return msg, nil
}

// ReceiveInto 实现 xfer.ReceiveIntoer：用 websocket Reader 直接读入 dst，避免
// conn.Read 为整条消息分配 []byte。消息大于 dst 时**不截断**：关闭连接并返回
// xfer.ErrReceiveBufferTooSmall（消息边界已无法安全续读）。
func (c *wsConn) ReceiveInto(ctx context.Context, dst []byte) (int, error) {
	_, r, err := c.conn.Reader(ctx)
	if err != nil {
		return 0, err
	}
	n, rerr := io.ReadFull(r, dst)
	if rerr == io.ErrUnexpectedEOF {
		// 消息短于 dst：ReadFull 已读到整条消息（EOF 早于填满 dst），n 即消息长度。
		rerr = nil
	}
	if rerr != nil {
		return 0, rerr
	}
	if n == len(dst) {
		// 恰好填满：可能刚好读完，也可能还有剩余 —— 再读 1 字节判定。
		var probe [1]byte
		m, perr := r.Read(probe[:])
		if m > 0 {
			_ = c.Close()
			return 0, xfer.ErrReceiveBufferTooSmall
		}
		if perr != nil && perr != io.EOF {
			return 0, perr
		}
	}
	wsStats.messagesRecv.Add(1)
	wsStats.bytesRecv.Add(int64(n))
	return n, nil
}

// maxMessageBytes 是单条 WebSocket 消息的最大字节数（1 MiB），作为本传输的
// 单条消息上限契约：恰好等于上限的消息可正常接收（coder/websocket 的
// SetReadLimit 内部对上限 +1，用于容纳 fin 帧），超过上限对端返回
// ErrMessageTooBig 并关闭连接。调用方发送前应确保单条消息不超过此值。
// mux 帧（8B 头 + 最多 64 KiB 负载）在隧道/流中继下均小于此值；
// 该上限仅用于防止恶意超大单帧耗尽内存。
const maxMessageBytes = 1 << 20

// writeTimeout 是 sendLoop 单次写出的超时。对端停止读取时 TCP 写缓冲满，
// 若不加超时，Write 会永久阻塞导致整条连接假死（心跳帧也无法写出）。
// 60s 远大于 mux 心跳周期（30s ping / 90s 超时），且覆盖 1MiB 单条消息在
// 慢链路（如移动网络）上的传输时间，不会误伤正常长连接。
const writeTimeout = 60 * time.Second

// Close 关闭 WebSocket 连接。
// 先 close(closeCh) 广播关闭信号释放阻塞在 Send 上的 goroutine，
// 再 CloseNow() 关闭底层 socket 中断 sendLoop 中阻塞的 Write，
// 最后等待 sendLoop 退出。
func (c *wsConn) Close() error {
	// markClosed 原子标记关闭；仅首个完成者 close(closeCh)，避免与 sendLoop
	// 写失败路径（failLoop）并发 close 导致 panic。CloseNow 幂等（coder 内部
	// casClosing），重复调用安全。
	if c.markClosed() {
		close(c.closeCh)
	}

	// CloseNow() 关闭底层 socket，中断 sendLoop 中阻塞的 Write。
	err := c.conn.CloseNow()

	// 等待 sendLoop 退出。
	c.wg.Wait()

	return err
}

// DialOptions 是 DialWithOptions 的连接选项。
//
// 注意：HTTPClient 为 nil 时，DialWithOptions 不注入任何 client，交由
// coder/websocket 库内部默认（每拨号独立连接池）——不落 http.DefaultClient
// （仓库硬规则：禁共享连接池，防被外部 CloseIdleConnections 打断在途请求）。
type DialOptions struct {
	// HTTPClient 用于建立连接。nil 时使用库内部默认拨号行为。
	// 需要跳过证书校验（如连接 auto-TLS 自签名 Hub）时，传入配置了
	// TLSClientConfig{InsecureSkipVerify: true} 的自定义 http.Client。
	HTTPClient *http.Client

	// Path 是 WS 升级路径（默认 "/ws"；空 = 默认）。与 addr 的 host:port
	// 组合成 ws://host:port/<path>（形态对齐 §5.3：两端一致才连通）。
	Path string

	// UpgradeHeader 是 WS 升级附加校验头值（形态对齐 §5.3）：非空时客户端发送
	// X-WebSocket-Profile: <值>，与服务端 WithUpgradeHeader 一致才连通（不替代
	// 标准 Upgrade: websocket——coder 库硬校验；只加自定义指纹头）。
	UpgradeHeader string
}

// urlPath 返回 URL 的 path 段（无则空）。
func urlPath(u string) string {
	if _, after, ok := strings.Cut(u, "://"); ok {
		rest := after
		if j := strings.IndexAny(rest, "/?"); j >= 0 {
			return rest[j:]
		}
		return ""
	}
	return ""
}

// ensureLeadingSlash 确保 path 以 / 开头。
func ensureLeadingSlash(p string) string {
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

// Dial 创建一个到 WebSocket 服务器的新连接。
// addr 可以是完整的 ws:// 或 wss:// URL，也可以是 host:port 格式。
// host:port 格式会转换为 ws://host:port/ws。
func Dial(ctx context.Context, addr string) (xfer.Conn, error) {
	return DialWithOptions(ctx, addr, DialOptions{})
}

// DialWithOptions 与 Dial 相同，但允许注入 HTTPClient 等连接选项
// （如自定义 TLS 配置，供 sclient --insecure 等场景使用）。
func DialWithOptions(ctx context.Context, addr string, opts DialOptions) (xfer.Conn, error) {
	url := resolveDialURL(addr, opts)
	conn, _, err := websocket.Dial(ctx, url, buildDialOptions(opts))
	if err != nil {
		return nil, err
	}
	wsStats.connsOpened.Add(1)
	return newWSConn(conn), nil
}

// resolveDialURL 把调用方地址归一化为 ws/wss URL：完整 ws/wss URL 按需拼接 Path；
// host:port 与 http(s):// 形式追加 Path（默认 /ws）或回落 ws:// 前缀。
func resolveDialURL(addr string, opts DialOptions) string {
	url := addr
	if strings.HasPrefix(url, "ws://") || strings.HasPrefix(url, "wss://") {
		// 完整 ws/wss URL：若带 Path 选项且 URL 无 path，则拼接（仅当 Path 显式非空）。
		if opts.Path != "" && urlPath(url) == "" {
			url += ensureLeadingSlash(opts.Path)
		}
		return url
	}
	// host:port 或 http(s):// 形式（httptest 等 http 升级场景）：拼 Path（默认 /ws）。
	path := opts.Path
	if path == "" {
		path = "/ws"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		return url + path
	}
	return "ws://" + addr + path // NOSONAR: S5332 — 仅调用方未提供 scheme 时的本地/内网回落；远程应显式传 wss://
}

// buildDialOptions 按注入的 HTTPClient / UpgradeHeader 构造拨号选项（两者皆空返回 nil）。
func buildDialOptions(opts DialOptions) *websocket.DialOptions {
	hasOpts := opts.HTTPClient != nil || opts.UpgradeHeader != ""
	if !hasOpts {
		return nil
	}
	do := &websocket.DialOptions{}
	if opts.HTTPClient != nil {
		do.HTTPClient = opts.HTTPClient
	}
	if opts.UpgradeHeader != "" {
		do.HTTPHeader = http.Header{"X-WebSocket-Profile": {opts.UpgradeHeader}}
	}
	return do
}

// wsListener is the shared implementation for both standalone Listen and
// mounted HandlerNode: it exposes Accept/Close/Addr against a connCh feed.
type wsListener struct {
	srv     *http.Server
	netLn   net.Listener
	connCh  chan xfer.Conn
	closeCh chan struct{}
	closeMu sync.Once
}

// Accept 阻塞等待一个新的 WebSocket 连接。
func (l *wsListener) Accept(ctx context.Context) (xfer.Conn, error) {
	select {
	case c := <-l.connCh:
		wsStats.connsOpened.Add(1)
		return c, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.closeCh:
		return nil, xfer.ErrConnClosed
	}
}

// Close 关闭监听器及其 HTTP 服务器。
func (l *wsListener) Close() error {
	l.closeMu.Do(func() {
		close(l.closeCh)
	})
	return l.srv.Close()
}

// Addr 返回监听器的网络地址。
func (l *wsListener) Addr() net.Addr {
	if l.netLn != nil {
		return l.netLn.Addr()
	}
	return nil
}

// HandlerNode 是可直接挂载到既有 HTTP mux 的 WebSocket 传输节点。
// 与 Listen 不同，它不创建独立 HTTP server，而是把 /{path} 升级端点
// 注册到调用方提供的 mux 上——这样节点连接与文件服务共用同一
// HTTP server（同一端口、TLS 与 Bearer 鉴权），避免孤儿端口。
type HandlerNode struct {
	connCh        chan xfer.Conn
	closeCh       chan struct{}
	closeMu       sync.Once
	upgradeHeader string // 非空 = 校验 Upgrade 请求头值（默认 websocket 标准；自定义时两端一致才连通）
}

// WithUpgradeHeader 设置 HandlerNode 的升级附加校验头值（形态对齐 §5.3）：
// 非空时 Accept 前校验 r.Header.Get("X-WebSocket-Profile") == 值，不匹配拒绝（400 可观测）。
// 标准 Upgrade: websocket 由 coder 库校验；此处只加自定义指纹头（不替代标准）。
func WithUpgradeHeader(h string) func(*HandlerNode) {
	return func(n *HandlerNode) { n.upgradeHeader = h }
}

// NewHandlerNode 创建一个可挂载的 WebSocket 传输节点。
// 调用方随后调用 AddToMux 注册升级端点，并循环 Accept 处理连接。
// 支持 WithUpgradeHeader 等选项。
func NewHandlerNode(opts ...func(*HandlerNode)) *HandlerNode {
	n := &HandlerNode{
		connCh:  make(chan xfer.Conn, 16),
		closeCh: make(chan struct{}),
	}
	for _, o := range opts {
		o(n)
	}
	return n
}

// AddToMux 将升级端点注册到指定 http.ServeMux 的 path 上。
func (n *HandlerNode) AddToMux(mux *http.ServeMux, path string) {
	if path == "" {
		path = "/ws"
	}
	// 防御性校验：ServeMux 的 pattern 必须以 / 开头（否则会被当作 host pattern
	// 或直接 panic）。非 / 开头自动补全，与 path=="" 默认 /ws 的容错风格一致。
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		// 附加指纹头校验（形态对齐 §5.3）：自定义值非空时校验 X-WebSocket-Profile == 值，
		// 不匹配拒绝（400 明确报错，禁静默降级）。标准 Upgrade 由 coder 库校验。
		if n.upgradeHeader != "" && r.Header.Get("X-WebSocket-Profile") != n.upgradeHeader {
			http.Error(w, "websocket: unsupported upgrade header", http.StatusBadRequest)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		// 先构造 wsConn（会启动 sendLoop goroutine）；若节点已关闭而走 closeCh
		// 分支，必须调用 wc.Close() 关闭内部 closeCh 释放 sendLoop，避免泄漏。
		wc := newWSConn(conn)
		select {
		case n.connCh <- wc:
		case <-n.closeCh:
			_ = wc.Close()
		}
	})
}

// Accept 阻塞等待一个新的 WebSocket 连接。
func (n *HandlerNode) Accept(ctx context.Context) (xfer.Conn, error) {
	select {
	case c := <-n.connCh:
		wsStats.connsOpened.Add(1)
		return c, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-n.closeCh:
		return nil, xfer.ErrConnClosed
	}
}

// Close 关闭节点，不再接受新连接。
// 使用 sync.Once 保证并发 Close 只 close(closeCh) 一次，与 wsListener.Close 对齐。
func (n *HandlerNode) Close() error {
	n.closeMu.Do(func() { close(n.closeCh) })
	return nil
}

// Listen 在指定地址启动 WebSocket 监听。
// addr 是 HTTP 监听地址（如 ":8080"）。升级端点固定在 /ws。
func Listen(ctx context.Context, addr string) (xfer.Listener, error) {
	netLn, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	l := &wsListener{
		netLn:   netLn,
		connCh:  make(chan xfer.Conn, 16),
		closeCh: make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		// 先构造 wsConn（会启动 sendLoop goroutine）；若监听器已关闭而走 closeCh
		// 分支，必须调用 wc.Close() 关闭内部 closeCh 释放 sendLoop，避免泄漏。
		wc := newWSConn(conn)
		select {
		case l.connCh <- wc:
		case <-l.closeCh:
			_ = wc.Close()
		}
	})
	l.srv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		_ = l.srv.Serve(netLn)
	}()
	return l, nil
}
