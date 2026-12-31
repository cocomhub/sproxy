// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package federation 承载跨 hub 中继转发（hub 联邦数据面 B）：本 hub 路由表未命中
// 目标节点时，把 relay 拨号请求转发到「上报该节点的联邦对端 hub」，实现
// A→hub1→hub2→B 链式中继。
//
// 复用对端 /api/relay/stream（SproxySig 认证 + CONNECT 风格 + mux 拨号帧），
// 不发明新协议；转发链每个环节都走既有认证（不能因跨 hub 跳过准入）。
//
// 装配面（HTTP 请求解析、故障转移、把结果写回客户端）留在 pkg/server 的
// RelayStreamHandler：本包只负责「向一个对端转发一条拨号」与防环元数据。
package federation

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/sproxysig"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// 跨 hub 转发防环元数据头（hop-by-hop，转发时附加；SproxySig 只签名
// method/path/query/body，头不参与签名——此处是转发链内部控制面）。
// 导出供装配层读取入站请求头（relayHopFrom / relayPathFrom）。
const (
	RelayForwardHopHeader  = "X-Relay-Hop"
	RelayForwardPathHeader = "X-Relay-Path"

	// DefaultRelayMaxHops 是跨 hub 转发链的最大跳数（防环硬上限）。
	// 链式路径 A→hub1→hub2→B 是 1 跳转发；上限 4 允许 5 级 hub 链，同时任何
	// 环路在 4 跳后被截断（不无限循环）。合理链式深度远小于此值。
	DefaultRelayMaxHops = 4

	// relayForwardHandshakeTimeout 是跨 hub 转发 CONNECT 握手的读写超时。
	// 必须大于对端 hub 的 relayStreamDialResultTimeout（12s）+ 处理余量，避免
	// 「叶子慢但合法」的拨号被本端提前放弃；对端崩溃/挂起时超时后以明确错误
	// 传播（转发链各环节超时有界，不静默挂起）。
	relayForwardHandshakeTimeout = 30 * time.Second
)

// StatusError 携带应回给客户端的 HTTP 状态码（跨 hub 转发错误映射）。
// 装配层（RelayStreamHandler 的故障转移）按 Status 决定回给客户端的状态码。
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("跨 hub 转发失败: HTTP %d: %s", e.Status, e.Message)
}

// FederationForwarder 跨 hub 中继转发器：把 relay 拨号请求转发到联邦对端 hub。
//
// 并发安全：无共享可变状态（对端 dialer 每 peer 缓存，由 mutex 保护懒加载）；
// PeerForNode 委托 *hub.FederationClient（自身加锁）。无后台 goroutine，
// Close 仅释放引用。
type FederationForwarder struct {
	fc      *hub.FederationClient
	hubID   string // 本 hub 身份（防环路径记录用；为空时不追加路径条目）
	maxHops int
	logger  *slog.Logger
	mu      sync.Mutex
	dialers map[string]*relayForwardDialer // peer.ID → 对端直连 dialer（懒加载）
}

// NewFederationForwarder 创建跨 hub 中继转发器。maxHops<=0 回落默认。
// fc 为 nil 时 PeerForNode 恒返回 false（转发不可用，等价未配置联邦）。
func NewFederationForwarder(fc *hub.FederationClient, hubID string, maxHops int, logger *slog.Logger) *FederationForwarder {
	if maxHops <= 0 {
		maxHops = DefaultRelayMaxHops
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &FederationForwarder{
		fc:      fc,
		hubID:   hubID,
		maxHops: maxHops,
		logger:  logger,
		dialers: make(map[string]*relayForwardDialer),
	}
}

// PeersForNode 返回上报目标节点的全部联邦对端（mesh 严格匹配），供故障转移按序尝试。
func (f *FederationForwarder) PeersForNode(id hub.NodeID, mesh string) []hub.FederationPeer {
	if f == nil || f.fc == nil {
		return nil
	}
	return f.fc.PeersForNode(id, mesh)
}

// MaxHops 返回转发链最大跳数。
func (f *FederationForwarder) MaxHops() int {
	if f == nil {
		return 0
	}
	return f.maxHops
}

// Forward 把 relay 拨号请求转发到对端 hub，返回对端已升级的双向字节流。
//
// 防环（DoD 2，自洽不依赖对端配置）：
//   - 跳数超限（incomingHop >= maxHops）→ *StatusError{508}
//   - 目标对端已在路径中（回源/环路）→ *StatusError{508}
//
// 路径（X-Relay-Path）追加两层标识，供下游 hub 做同样的防环检查：
//   - **下一跳 peer.ID（总是追加）**：与对端解析目标时的 peer.ID 同一命名空间，
//     环路检查自洽——无需各 hub 的 node_id 与 peer.id 跨命名空间一致即可生效；
//   - **本 hub 身份 hubID（配置了 node_id 时追加）**：对端把「请求来自哪个 hub」
//     与本端解析结果比对，配置一致时在回源前一跳即拒绝（更严格）。
//
// 上游非 200 状态映射为 *StatusError{状态码}；网络/握手错误映射 502。
func (f *FederationForwarder) Forward(ctx context.Context, peer hub.FederationPeer, target, addr string, incomingHop int, path []string) (net.Conn, error) {
	if incomingHop >= f.maxHops {
		return nil, &StatusError{http.StatusLoopDetected, fmt.Sprintf("跨 hub 转发跳数超限（max=%d）", f.maxHops)}
	}
	if slices.Contains(path, peer.ID) {
		return nil, &StatusError{http.StatusLoopDetected, "检测到转发环路：目标 hub 已在路径中，拒绝回源"}
	}
	nextHop := incomingHop + 1
	nextPath := append([]string{}, path...)
	if f.hubID != "" {
		nextPath = append(nextPath, f.hubID) // 本 hub 身份（配置 node_id 时追加）
	}
	nextPath = append(nextPath, peer.ID) // 下一跳 peer ID（自洽防环）
	headers := map[string]string{
		RelayForwardHopHeader:  strconv.Itoa(nextHop),
		RelayForwardPathHeader: strings.Join(nextPath, ","),
	}
	d := f.dialerFor(peer)
	conn, err := d.Dial(ctx, peer, target, addr, headers)
	if err != nil {
		return nil, f.mapUpstreamError(peer, err)
	}
	return conn, nil
}

// dialerFor 获取（懒加载）到指定对端的直连 dialer。
func (f *FederationForwarder) dialerFor(peer hub.FederationPeer) *relayForwardDialer {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.dialers[peer.ID]; ok {
		return d
	}
	d := &relayForwardDialer{logger: f.logger}
	f.dialers[peer.ID] = d
	return d
}

// mapUpstreamError 把对端 /api/relay/stream 的错误映射为 *StatusError。
// 非 200 状态透传（508 防环、404 目标不存在、502/504 上游失败等）；
// 401/403 映射 502——对端拒绝的是本 hub 的 peer 凭据（网关侧配置错误），
// 不应把「上游未授权」误报成「客户端未授权」。网络/握手错误回落 502。
func (f *FederationForwarder) mapUpstreamError(peer hub.FederationPeer, err error) error {
	if fse, ok := errors.AsType[*StatusError](err); ok {
		status := fse.Status
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			status = http.StatusBadGateway
		}
		return &StatusError{status, fmt.Sprintf("上游 hub %s: %s", peer.ID, fse.Message)}
	}
	return &StatusError{http.StatusBadGateway, fmt.Sprintf("连接上游 hub %s 失败: %v", peer.ID, err)}
}

// Close 释放对端直连 dialer 引用。不中断在途转发——活跃转发连接由各自
// serveForwarded 的 defer upstream.Close() 负责收尾。
func (f *FederationForwarder) Close() {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialers = make(map[string]*relayForwardDialer)
}

// relayForwardDialer 向对端 hub 发起 /api/relay/stream CONNECT 拨号。
// 与 pkg/client.RelayStream 同协议（raw HTTP CONNECT + SproxySig + 握手 deadline +
// ctx watchdog + 缓冲读），但独立实现以保持服务端不依赖 pkg/client
// （避免 import cycle：pkg/client 的 e2e 测试反向依赖 pkg/server）。
type relayForwardDialer struct {
	logger *slog.Logger
}

// forwardRequestBody 是 /api/relay/stream 的转发请求体：只含普通 TCP 转发的三字段
// （字段名与对端 handler 解析的 pkg/server.RelayStreamRequest 一致）。E2E/Path 两个
// 可选字段不属于跨 hub 转发（转发只在 hub 之间建明文中继流，端到端加密由拨号方在内层
// 自行建立），故这里不携带。
type forwardRequestBody struct {
	Target string `json:"target"`
	Type   string `json:"type"`
	Addr   string `json:"addr"`
}

// Dial 建立到对端 hub 的 /api/relay/stream 双向字节流。
func (d *relayForwardDialer) Dial(ctx context.Context, peer hub.FederationPeer, target, addr string, headers map[string]string) (net.Conn, error) {
	body, err := json.Marshal(forwardRequestBody{Target: target, Type: "tcp", Addr: addr})
	if err != nil {
		return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("序列化转发请求失败: %v", err)}
	}

	u, err := url.Parse(peer.URL)
	if err != nil {
		return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("解析对端 URL %q 失败: %v", peer.URL, err)}
	}
	scheme, host := u.Scheme, u.Host
	if host == "" {
		return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("对端 URL %q 无效", peer.URL)}
	}

	// 握手阶段有界（对齐 pkg/client I33）：deadline 取 min(ctx deadline, 30s)；
	// **TCP 连接与 TLS 握手都在该 deadline 内**（TLS 握手在设 socket deadline 之后执行，
	// 不受无 deadline 的 ctx 影响，防对端 TLS 黑洞无限阻塞）。ctx-watchdog 在 ctx 取消时
	// 立即关闭底层连接。握手完成后清除 deadline，长连接数据面不受影响。
	handshakeDeadline := relayForwardMinDeadline(ctx, time.Now().Add(relayForwardHandshakeTimeout))

	raw, err := relayForwardDialTLS(ctx, peer, host, scheme, handshakeDeadline)
	if err != nil {
		return nil, err
	}

	// 请求/响应阶段重新计时：TLS 握手可能已消耗部分预算，重置为 min(ctx, now+30s)——
	// 防慢连接下对端合法叶子拨号（≤12s）被残量 deadline 误判 502（评审 Minor-5）。
	// http 分支刚设过 deadline，重置仅微小延长，无副作用。
	handshakeDeadline = relayForwardMinDeadline(ctx, time.Now().Add(relayForwardHandshakeTimeout))
	if derr := raw.SetDeadline(handshakeDeadline); derr != nil {
		_ = raw.Close()
		return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("设置握手 deadline 失败: %v", derr)}
	}

	cleanup := relayForwardWatchdog(ctx, raw)
	defer cleanup()

	// 写 CONNECT 风格请求：SproxySig 签名（对端凭据）+ 防环头。
	if werr := relayForwardWriteRequest(raw, peer, host, body, headers); werr != nil {
		return nil, werr
	}

	// 读响应状态行（CONNECT 风格；不用 http.ReadResponse——200 后紧跟数据面字节，
	// ReadResponse 会把数据当 body 消费，破坏流）。
	br := bufio.NewReader(raw)
	fse, rerr := relayForwardReadResponse(br, raw)
	if rerr != nil {
		return nil, rerr
	}
	if fse != nil {
		return nil, fse
	}

	// 清除握手 deadline：长连接数据面（SSH 等）不受残留 deadline 影响。
	_ = raw.SetDeadline(time.Time{})

	// 返回原始连接（bufio.Reader 中可能已缓冲后续数据，包装回 raw）。
	return &relayForwardConn{Conn: raw, reader: br}, nil
}

// relayForwardMinDeadline 取 ctx 的 deadline 与 base 的较早者作为握手预算上限。
func relayForwardMinDeadline(ctx context.Context, base time.Time) time.Time {
	if dl, ok := ctx.Deadline(); ok && dl.Before(base) {
		return dl
	}
	return base
}

// relayForwardDialTLS 拨号到对端并完成握手（TCP + TLS），握手 deadline 已设置。
// 失败返回 *StatusError（502 类）。TLS 握手在设 socket deadline 之后执行，
// 防对端 TLS 黑洞无限阻塞（ctx-watchdog 兜底取消）。
func relayForwardDialTLS(ctx context.Context, peer hub.FederationPeer, host, scheme string, handshakeDeadline time.Time) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	switch scheme {
	case "https", "wss":
		raw, err := dialer.DialContext(ctx, "tcp", host) // TCP 连接（15s 内）
		if err != nil {
			return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("连接对端 %s 失败: %v", host, err)}
		}
		if derr := raw.SetDeadline(handshakeDeadline); derr != nil {
			_ = raw.Close()
			return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("设置握手 deadline 失败: %v", derr)}
		}
		tlsCfg, cerr := relayForwardTLSConfig(peer, host)
		if cerr != nil {
			_ = raw.Close()
			return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("构造对端 TLS 配置失败: %v", cerr)}
		}
		tlsConn := tls.Client(raw, tlsCfg)
		if herr := tlsConn.HandshakeContext(ctx); herr != nil {
			_ = raw.Close()
			return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("对端 %s TLS 握手失败: %v", host, herr)}
		}
		return tlsConn, nil
	case "http", "ws":
		raw, err := dialer.DialContext(ctx, "tcp", host)
		if err != nil {
			return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("连接对端 %s 失败: %v", host, err)}
		}
		if derr := raw.SetDeadline(handshakeDeadline); derr != nil {
			_ = raw.Close()
			return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("设置握手 deadline 失败: %v", derr)}
		}
		return raw, nil
	default:
		return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("不支持的对端 URL scheme %q", scheme)}
	}
}

// relayForwardWatchdog 启动 ctx 看门狗：ctx 取消时立即关闭底层连接（防在途请求悬挂）。
// 返回的 cleanup 需在握手完成后调用，以停狗并等待其退出。
func relayForwardWatchdog(ctx context.Context, raw net.Conn) (cleanup func()) {
	stopWatchdog := make(chan struct{})
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		select {
		case <-ctx.Done():
			_ = raw.Close()
		case <-stopWatchdog:
		}
	}()
	return func() {
		select {
		case <-stopWatchdog:
		default:
			close(stopWatchdog)
		}
		<-watchdogDone
	}
}

// relayForwardWriteRequest 向对端写 CONNECT 风格请求：SproxySig 签名（对端凭据）+ 防环头。
// 头卫生拒绝含 CR/LF 或其它控制字符的字段（防注入）。失败已关闭底层连接并回 502 类错误。
func relayForwardWriteRequest(raw net.Conn, peer hub.FederationPeer, host string, body []byte, headers map[string]string) error {
	path := "/api/relay/stream"
	var b strings.Builder
	fmt.Fprintf(&b, "POST %s HTTP/1.1\r\n", path)
	fmt.Fprintf(&b, "Host: %s\r\n", host)
	b.WriteString("Content-Type: application/json\r\n")
	fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	if peer.AccessKeySecret != "" {
		now := time.Now()
		h := sproxysig.Header{Version: sproxysig.Version, AK: peer.AccessKey, EntryID: peer.AccessKeyID,
			TS: now.UnixMilli(), Exp: now.Add(sproxysig.DefaultExpiry).UnixMilli(),
			Nonce: sproxysig.NewNonce(), BodySHA256: sproxysig.BodyHash(body)}
		fmt.Fprintf(&b, "Authorization: %s\r\n", sproxysig.SignAndFormat(peer.AccessKeySecret, h, http.MethodPost, path, ""))
	}
	for k, v := range headers {
		// 头卫生（RFC 7230 字段值只允许 vchar + SP/HTAB）：拒绝 CR/LF（防注入）
		// 与其它的控制字符（防对端解析歧义）。本端构造，防未来调用方传入脏值。
		if !validHeaderField(k, v) {
			_ = raw.Close()
			return &StatusError{http.StatusBadGateway, fmt.Sprintf("非法转发头 %q（含控制字符）", k)}
		}
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	b.WriteString("Connection: close\r\n\r\n")
	if _, werr := io.WriteString(raw, b.String()); werr != nil {
		_ = raw.Close()
		return &StatusError{http.StatusBadGateway, fmt.Sprintf("写请求头失败: %v", werr)}
	}
	if _, werr := raw.Write(body); werr != nil {
		_ = raw.Close()
		return &StatusError{http.StatusBadGateway, fmt.Sprintf("写请求体失败: %v", werr)}
	}
	return nil
}

// relayForwardReadResponse 读对端响应状态行与头（CONNECT 风格，不用 http.ReadResponse）。
// 非 200 归一为 *StatusError（状态码/非法状态行 → 502）；200 则读完头到空行。
// 返回第一个返回值为非 200 时的状态错误，第二个为读写错误；两者同时非 nil 不会发生。
func relayForwardReadResponse(br *bufio.Reader, raw net.Conn) (*StatusError, error) {
	statusLine, rerr := br.ReadString('\n')
	if rerr != nil {
		_ = raw.Close()
		return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("读响应状态失败: %v", rerr)}
	}
	parts := strings.SplitN(strings.TrimSpace(statusLine), " ", 3)
	status := 0
	if len(parts) >= 2 {
		status, _ = strconv.Atoi(parts[1])
	}
	// 状态码无法解析（非法状态行）→ 归一为 502（Bad Gateway），避免 status=0
	// 落入 http.Error(w, msg, 0) 产生畸形响应。
	if status != http.StatusOK {
		return relayForwardReadErrorStatus(br, raw, statusLine, parts, status), nil
	}
	// 读取剩余响应头直到空行（200 后数据面字节可能已预读进 br，buffered conn 保留）。
	for {
		line, hdrErr := br.ReadString('\n')
		if hdrErr != nil {
			_ = raw.Close()
			return nil, &StatusError{http.StatusBadGateway, fmt.Sprintf("读响应头失败: %v", hdrErr)}
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	return nil, nil
}

// relayForwardReadErrorStatus 解析非 200 状态行构造 *StatusError（非法状态行归一 502）。
//
// 原因取自**响应体**（body 空才回落到状态行 reason）——但标准 HTTP 响应在状态行后还有
// 头部块（到空行为止），必须先跳过它：否则对端写 `Content-Length: 0` 时这段**头文本**
// 会被当成原因透传给客户端（实测：`上游 hub hubA: Content-Length: 0`），原始状态原因
// 反而丢失。
func relayForwardReadErrorStatus(br *bufio.Reader, raw net.Conn, statusLine string, parts []string, status int) *StatusError {
	body := readForwardErrorBody(br)
	_ = raw.Close()
	reason := strings.TrimSpace(string(body))
	if reason == "" && len(parts) >= 3 {
		reason = strings.TrimSpace(parts[2])
	}
	if status < 100 || status > 999 {
		status = http.StatusBadGateway
		reason = fmt.Sprintf("对端返回非法状态行 %q", strings.TrimSpace(statusLine))
	}
	return &StatusError{status, reason}
}

// readForwardErrorBody 跳过非 200 响应的头部块（读到空行），返回其后的响应体（最多 4 KiB）。
//
// 兼容两类对端：① 标准 HTTP（状态行 + `k: v` 头 + 空行 + body）；② 无头块直接写 body
// 的旧式对端（首行不含 `:` ⇒ 整段就是 body）。头没结束就 EOF ⇒ 已读内容原样作为 body
// （不吞掉诊断信息）。
func readForwardErrorBody(br *bufio.Reader) []byte {
	var first string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return []byte(first + line)
		}
		if line == "\r\n" || line == "\n" {
			break // 空行 ⇒ 头块结束，其后才是 body
		}
		if !strings.Contains(line, ":") {
			first = line // 首行不是头 ⇒ 旧式对端直接给 body
			break
		}
	}
	rest, _ := io.ReadAll(io.LimitReader(br, 4<<10))
	return append([]byte(first), rest...)
}

// relayForwardConn 包装 bufio.Reader（握手时可能已预读数据面字节）为 net.Conn。
// 不支持并发读（bufio.Reader 非并发安全），调用方须保证同一时刻只有一个 goroutine
// Read——与 pkg/client bufferedNetConn 的并发约束一致（S46）。
type relayForwardConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *relayForwardConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

// CloseWrite 透传到底层连接（如 *net.TCPConn / *tls.Conn），支持 SSH 等半关闭协议。
// 底层不支持 CloseWrite 时返回错误而非 panic（防御而非崩溃）。
func (c *relayForwardConn) CloseWrite() error {
	type closeWriter interface{ CloseWrite() error }
	if cw, ok := c.Conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

// relayForwardTLSConfig 构造到对端 hub 的 TLS 配置（fail-closed，与联邦拉取一致）：
//   - CAFile 非空 → 用该 CA 构建专属证书池严格校验（ServerName 由 URL host 自动校验）；
//     文件缺失/无有效 PEM 返回 error（fail-fast，与 FederationClient 构造期一致，
//     不静默回落系统根——否则 peer 的 CA 在运行期被删除后转发会悄悄放宽校验）。
//   - InsecureSkipVerify → 跳过校验（仅 loopback peer，Config.Validate 已强制）；
//   - 默认 → 系统根证书池严格校验。
func relayForwardTLSConfig(peer hub.FederationPeer, serverName string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	switch {
	case peer.CAFile != "":
		pem, err := os.ReadFile(peer.CAFile)
		if err != nil {
			return nil, fmt.Errorf("读取 CA 文件 %s: %w", peer.CAFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA 文件 %s 无有效 PEM 证书", peer.CAFile)
		}
		cfg.RootCAs = pool
	case peer.InsecureSkipVerify:
		// 仅 loopback peer（Config.Validate 已拒绝远程 + insecure）。
		cfg.InsecureSkipVerify = true //nolint:gosec // 用户仅对本 loopback peer 显式配置跳过证书校验（本机自签开发/测试）
	}
	return cfg, nil
}

// validHeaderField 校验 HTTP 头字段名/值是否合法（RFC 7230）：字段值只允许
// visible chars、空格与水平制表符；拒绝 CR/LF（注入）及其它控制字符。
func validHeaderField(k, v string) bool {
	check := func(s string) bool {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == '\t' {
				continue
			}
			if c < 0x20 || c == 0x7f {
				return false
			}
		}
		return true
	}
	return k != "" && check(k) && check(v)
}
