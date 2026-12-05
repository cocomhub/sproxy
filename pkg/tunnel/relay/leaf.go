// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package relay 提供中继叶子侧的流接收与分发逻辑。
//
// 叶子节点（如 sclient relay start / portal）连接 hub 后，通过一条 mux
// 接收到达的流。每条流的首帧是 [4B big-endian length][json]：
//
//   - {"dial":"addr"} → 任意 TCP 流中继（出口模式，--dial-allow）
//   - 否则 → 隧道 HTTP 元数据（tunnel.Request），转发到本地 HTTP 服务
//
// 该包同时被 cmd/sclient 与 pkg/server 测试复用，避免逻辑重复。
package relay

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"

	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/iostream"
	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
)

// dialAuditPath 返回出口拨号的审计路径类型（T6）：优先取 DialRequest.Path
// （调用方显式声明 via-relay/via-direct）；为空时回落 AwaitResult 判定
// （带 await_result = 经中间节点走 X 出口，无 = 普通直连 mDNS/DialWebRTC）。
// 仅用于审计日志展示，不参与任何协议/路由决策。
func dialAuditPath(d hub.DialRequest) string {
	if d.Path != "" {
		return d.Path
	}
	if d.AwaitResult {
		return "via"
	}
	return "direct"
}

// pumpGracePeriod 是 pump 第二方向完成收尾的宽限期：第一方向完成（已传播
// 半关闭）后，第二方向需在此时间内完成；超时视为对端非合作，强制关闭两端
// 防 goroutine / FD 泄漏。长连接（双向持续活跃）不触发宽限期——计时器只在
// 某方向完成且另一方向仍空闲时启动。
const pumpGracePeriod = 60 * time.Second

// logWriteDialFrameFail 是写拨号结果帧失败告警文案（三条出口路径共用）。
const logWriteDialFrameFail = "写拨号结果帧失败"

// ServeOptions 配置 Serve 的拨号策略。
type ServeOptions struct {
	// DialPolicy 出口模式下的目标地址校验 + 解析策略。
	// 返回 (resolvedAddr, ok)：ok 表示放行，resolvedAddr 是实际应拨的地址
	// （主机名会解析为具体 IP，防 DNS rebinding TOCTOU）。
	// nil 时使用 DialAllowed（严格：仅允许公网目标）。
	DialPolicy func(addr string) (resolvedAddr string, ok bool)

	// DialResultFrames 控制叶子在出口拨号后是否向对端回写拨号结果帧
	// [4B len][{"dial_result":"ok"}] / [{"dial_result":"error","message":...}]（I27）。
	// hub 的 /api/relay/stream 在写 200 前读取该帧，据此返回 200/502/504，
	// 使 200 语义变为「数据面就绪」而非「已受理」。
	// 仅经 hub 中继的 relay start 需开启；webrtc 直连（p2p listen）必须保持
	// false——否则结果帧会被对端当远程数据透传，污染数据流。
	DialResultFrames bool

	// E2EServe 是端到端加密解密回调（由 mesh 装配层注入，避免 relay→mesh 包级环）。
	// e2e dial 帧（DialRequest.E2E=true）时调用：把密文流（mux.Stream 满足
	// io.ReadWriteCloser）解密为明文流（net.Conn），供 pump 到出口拨号目标。
	// **meta 是已读的首帧原始字节**（[4B len][JSON] 的 JSON 部分，leaf.go dOK 分支
	// 已消费首帧判断帧类型）——回调不得再读帧（否则与 ServeE2EStream 的读帧错位）。
	// 为 nil 时收到 e2e 帧 → fail-closed 告警 + 回错误结果帧（禁静默明文降级）。
	// 仅依赖 tunnel 包（不 import mesh）——装配层把 mesh.ServeE2EStream 包成闭包注入。
	E2EServe func(ctx context.Context, conn io.ReadWriteCloser, identity *tunnel.Identity, pins []string, meta []byte) (net.Conn, error)

	// Identity 是本端长时身份（端到端加密用，传给 E2EServe 回调；nil = 纯 ECDH）。
	// 注：装配层经 E2EServeClosure 捕获 identity/pins 注入闭包，本字段作为回调
	// 参数的双保险（闭包捕获为 0 时回落）——装配可不填（冗余调试用途）。
	Identity *tunnel.Identity
	// Pins 是端到端加密对端指纹白名单（传给 E2EServe 回调；空 = 纯 ECDH 防窃听）。
	Pins []string

	// MaxConcurrentStreams 是同时处理的中继流上限（0 = defaultMaxConcurrentStreams）。
	// 每流 = goroutine + 出口连接/窗口缓冲；达上限暂停 Accept（mux acceptCh 继续缓冲，
	// 超出由 mux 拒绝）——背压，防单连接无限开流。
	MaxConcurrentStreams int
}

// Serve 是叶子侧的流接收循环。
// localAddr 是本地 HTTP 服务地址（HTTP 中继转发目标）；
// dialAllow 为 true 时启用出口模式（收到 dial 帧可出站连接）。
//
// 契约：Serve 是接受循环，只在接受侧终止时返回，且返回值按终止原因分两种语义：
//
//   - **ctx 取消（正常关闭）→ 返回 nil**；
//   - **终止性错误（ctx 仍存活，如 mux 被 Close）→ 返回非 nil**。
//
// 即：**在父 ctx 存活期间，返回非 nil ⟺ 本次 serve 因终止性错误结束**，而非
// 正常关闭（「mux 关闭」与「ctx 取消」并发时按 ctx 取消收尾返回 nil，故该双条件
// 句需要「父 ctx 存活」这一限定才严格成立）。这条不变量与同族循环一致
// （pkg/tunnel/mesh 的 runDiscoveryLoop / runWebRTCAcceptLoop 均为「ctx 取消 →
// return nil」；同属该包的 Gateway.Serve 形状不同——其 accept 循环在 goroutine 内
// 裸 return，外层在 **accept 循环路径上**无条件返回 nil（该路径上不存在 ctx 错误
// 可报；监听地址非法/非 loopback fail-closed/监听失败等**前置 setup 错误仍在进入
// 循环前**以非 nil 返回，故上述「非 nil ⟺ 终止性错误」双条件句不适用于它）。
// 调用方据此区分处理：
//
//   - `if err != nil` 判空**有意义**（err 既可 nil 也可非 nil，非恒真比较，
//     staticcheck SA4023 不会告警），需要告警/上报/退避重连的调用点应保留该守卫；
//   - 仅记录日志的调用点（如 pkg/tunnel/mesh 的直连链路 Debug）可以无条件记录，
//     正常关闭时会打印 error=<nil>，语义正确。
//
// 注意：不得把 ctx 取消重新包装成 error 返回——那会让所有调用方的判空重新变成
// 恒真（SA4023），也会把优雅停机误报成异常终止。
func Serve(ctx context.Context, m *mux.Mux, localAddr string, dialAllow bool, httpClient *http.Client, logger *slog.Logger, opts ...ServeOptions) error {
	if logger == nil {
		logger = slog.Default()
	}
	sOpts := mergeServeOptions(opts)
	dialPolicy := DialAllowed
	if sOpts.DialPolicy != nil {
		dialPolicy = sOpts.DialPolicy
	}
	maxStreams := sOpts.MaxConcurrentStreams
	if maxStreams <= 0 {
		maxStreams = defaultMaxConcurrentStreams
	}
	sem := make(chan struct{}, maxStreams)
	for {
		stream, err := m.Accept(ctx)
		if err != nil {
			if ctx.Err() != nil {
				// 正常关闭：Accept 因 ctx 取消而返回，不是错误（见上方契约）。
				return nil
			}
			// ctx 仍存活：mux 被关闭等终止性错误，如实上报。
			return err
		}
		// 并发流上限（DoS 背压）：每流一个 goroutine + 出口连接/窗口缓冲；达上限暂停
		// Accept，由 mux acceptCh（64）继续缓冲，超出后 mux 拒绝新流。
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			_ = stream.Close()
			return nil
		}
		go func() {
			defer func() { <-sem }()
			serveStream(ctx, m, stream, serveCtx{localAddr: localAddr, dialAllow: dialAllow, dialPolicy: dialPolicy, httpClient: httpClient, logger: logger}, sOpts)
		}()
	}
}

// defaultMaxConcurrentStreams 是 Serve 的默认并发流上限（与 hub/tunnel 的 256 同量级）。
// 正常 relay 并发远低于该值；超出走背压（暂停 Accept），不直接报错。
const defaultMaxConcurrentStreams = 256

// mergeServeOptions 合并调用方传入的可选 Serve 配置：后者覆盖前者（逐字段判定）。
func mergeServeOptions(opts []ServeOptions) ServeOptions {
	sOpts := ServeOptions{}
	for _, o := range opts {
		if o.DialPolicy != nil {
			sOpts.DialPolicy = o.DialPolicy
		}
		if o.DialResultFrames {
			sOpts.DialResultFrames = true
		}
		if o.E2EServe != nil {
			sOpts.E2EServe = o.E2EServe
		}
		if o.Identity != nil {
			sOpts.Identity = o.Identity
		}
		if len(o.Pins) > 0 {
			sOpts.Pins = o.Pins
		}
		if o.MaxConcurrentStreams > 0 {
			sOpts.MaxConcurrentStreams = o.MaxConcurrentStreams
		}
	}
	return sOpts
}

// serveCtx 是 Serve 会话的共享上下文（本地服务地址 + 出口拨号策略 + HTTP 客户端 +
// 日志），收敛 serveStream/dispatchStreamFrame/handleDialFrame 间的重复传递
// （避免 go:S107 参数爆炸）。
type serveCtx struct {
	localAddr  string
	dialAllow  bool
	dialPolicy func(string) (string, bool)
	httpClient *http.Client
	logger     *slog.Logger
}

// dialOut 是一次出口拨号的产出上下文（对端流 + dial 帧 + 解析地址 + 日志 + 首帧字节），
// 供 e2e 解密泵送路径共用。
type dialOut struct {
	s        mux.Stream
	d        hub.DialRequest
	dialAddr string
	logger   *slog.Logger
	meta     []byte
}

// serveStream 处理单条中继流：读首帧、按帧类型分派（UDP 映射 / TCP dial / HTTP 中继）。
// 原为 Serve 内联的每流 goroutine 闭包，抽取为独立函数以降低 Serve 认知复杂度。
// 每流处理不可信输入，panic 会击穿到整个进程（叶子被恶意对端 DoS 的路径）——
// 兜底 recover 防止进程崩溃。
func serveStream(ctx context.Context, m *mux.Mux, s mux.Stream, sc serveCtx, sOpts ServeOptions) {
	defer func() {
		if r := recover(); r != nil {
			sc.logger.Error("中继流处理 panic", "panic", r)
		}
	}()
	defer s.Close()

	meta, ok := readStreamMeta(s, sc.logger)
	if !ok {
		return
	}
	dispatchStreamFrame(ctx, m, s, meta, sc, sOpts)
}

// readStreamMeta 读取中继流首帧 [4B big-endian length + payload]，返回其 JSON 内容。
// 长度非法（0 或超 MaxMetadataBytes）/ 读失败时记录日志并返回 ok=false。
func readStreamMeta(s mux.Stream, logger *slog.Logger) ([]byte, bool) {
	lenBuf := make([]byte, 4)
	if _, rerr := io.ReadFull(s, lenBuf); rerr != nil {
		logger.Warn("中继流: 读首帧长度失败", "error", rerr)
		return nil, false
	}
	metaLen := binary.BigEndian.Uint32(lenBuf)
	if metaLen == 0 || metaLen > tunnel.MaxMetadataBytes {
		logger.Warn("中继流: 非法帧长度", "len", metaLen)
		return nil, false
	}
	meta := make([]byte, metaLen)
	if _, rerr := io.ReadFull(s, meta); rerr != nil {
		logger.Warn("中继流: 读首帧内容失败", "error", rerr)
		return nil, false
	}
	return meta, true
}

// dispatchStreamFrame 解析首帧并按帧类型分派（UDP 映射 / TCP dial / HTTP 中继）。
// 三种帧类型字段互斥，但恶意帧可同时携带 udp/method 等键，统一解析后按
// "仅命中一种"分派，防带 method 的帧被 udp 键劫持。
func dispatchStreamFrame(ctx context.Context, m *mux.Mux, s mux.Stream, meta []byte, sc serveCtx, sOpts ServeOptions) {
	var ur hub.UDPRequest
	var d hub.DialRequest
	var req tunnel.Request
	uErr := json.Unmarshal(meta, &ur)
	dErr := json.Unmarshal(meta, &d)
	rErr := json.Unmarshal(meta, &req)
	uOK := uErr == nil && ur.UDP != ""
	dOK := dErr == nil && d.Dial != ""
	rOK := rErr == nil && req.Method != ""

	// UDP 映射帧：仅当非 dial 非 HTTP 时才生效（该 mux 作为 UDP 数据报通道）。
	if uOK && !dOK && !rOK {
		if !sc.dialAllow {
			sc.logger.Warn("收到 UDP 映射帧但未开启 --dial-allow", "addr", ur.UDP)
			return
		}
		handleUDPMap(ctx, m, s, ur.UDP, sc.dialPolicy, sc.logger)
		return
	}
	// TCP dial 帧
	if dOK && !rOK {
		handleDialFrame(ctx, s, d, sc, sOpts, meta)
		return
	}

	// 否则按隧道 HTTP 中继处理（req 已在上方统一解析）。
	if !rOK {
		sc.logger.Warn("无法解析的中继帧", "meta", string(meta))
		return
	}
	serveHTTP(ctx, s, sc.localAddr, req, sc.httpClient, sc.logger)
}

// handleDialFrame 处理 TCP dial 帧：拨号策略校验 + 出口拨号，再按帧类型
// 分派到透传 / 解密 / 明文三条泵送路径。
func handleDialFrame(ctx context.Context, s mux.Stream, d hub.DialRequest, sc serveCtx, sOpts ServeOptions, meta []byte) {
	if !sc.dialAllow {
		sc.logger.Warn("收到 dial 帧但未开启 --dial-allow", "addr", d.Dial)
		writeDialErrorResult(s, d, sOpts, "未开启 --dial-allow")
		return
	}
	// 策略返回实际应拨的地址（已解析 IP，防 DNS rebinding TOCTOU）
	resolved, ok := sc.dialPolicy(d.Dial)
	if !ok {
		sc.logger.Warn("出口模式收到非法 dial 地址", "addr", d.Dial, "path", dialAuditPath(d))
		writeDialErrorResult(s, d, sOpts, "地址未通过拨号策略")
		return
	}
	dialAddr := resolved
	if dialAddr == "" {
		dialAddr = d.Dial
	}
	sc.logger.Info("出口拨号", "addr", d.Dial, "dial", dialAddr, "path", dialAuditPath(d))
	remote, derr := net.DialTimeout("tcp", dialAddr, 10*time.Second)
	if derr != nil {
		sc.logger.Warn("出口拨号失败", "addr", d.Dial, "error", derr, "path", dialAuditPath(d), "dial", dialAddr)
		writeDialErrorResult(s, d, sOpts, derr.Error())
		return
	}
	defer remote.Close()
	// X 侧透传分支（via-relay 多跳 E2E）：e2e dial 帧带 Path="via-relay"
	// （L 经 X 中继到 T）时，X 是**中间节点**——不做解密（E2EServe 不调用），
	// 而是把 **Path 置空**的 e2e 帧写回出口连接（T 侧据此识别自己是对端并
	// 解密），再双向泵送密文字节。X 全程不见明文（T1 红线：X 持 SK 也
	// 读不到明文——X 是纯字节泵）。
	//
	// 与 E2EServe 解密分支的关系：本分支处理「X 是中间节点」的帧（L 显式
	// 标记 Path="via-relay"）；解密分支处理「X 是最终目标 T」的帧（Path 空，
	// 如 mesh connect 直连 T、或 X 透传后 T 收到的改写帧）。
	// 失败处理：拨号失败 / 写帧失败 → 回错误结果帧（与解密分支对称，
	// 方案 B 回帧条件一致）。
	if d.E2E && d.Path == "via-relay" {
		handleE2ERelay(s, remote, d, dialAddr, sOpts, sc.logger)
		return
	}
	// 端到端加密（e2e dial 帧，T1 字节流形态）：出口拨号后先把密文流解密为
	// 明文流（E2EServe 回调），再 pump 解密流到 remote（本地服务）。X 中间
	// 节点（二期 via-node）不透传到本分支（走 ServeE2ERelayStream）。
	// fail-closed：e2e 帧但未装配 E2EServe → 告警 + 回错误结果帧（禁静默
	// 明文降级——安全开关生效状态必须可观测）。
	if d.E2E {
		handleE2EDecrypt(ctx, remote, dialOut{s: s, d: d, dialAddr: dialAddr, logger: sc.logger, meta: meta}, sOpts)
		return
	}
	// 记录拨号成功：让对端（mesh connect）与运维可确认出口数据通路就绪。
	// 方案 B：回帧条件 = sOpts.DialResultFrames && d.AwaitResult——仅对显式
	// 请求回帧的拨号（via-relay hub 中继、via-direct 打洞直连）回帧；普通直连
	// 帧（mDNS/DialWebRTC 无 await_result）不回帧，防结果帧污染 webrtc 数据流。
	handlePlainDial(s, remote, d, sOpts, sc.logger)
}

// writeDialErrorResult 满足回帧条件（DialResultFrames 且 AwaitResult，I27）时，
// 向对端回写拨号错误结果帧。三条出口路径共用同一回帧条件。
func writeDialErrorResult(s mux.Stream, d hub.DialRequest, sOpts ServeOptions, message string) {
	if sOpts.DialResultFrames && d.AwaitResult {
		_ = writeDialResultFrame(s, &hub.DialResultFrame{DialResult: hub.DialResultError, Message: message})
	}
}

// writeDialOKResult 满足回帧条件时先回写 ok 结果帧，hub 读到后才返回 200；
// 随后进入 pump，数据面就绪。
func writeDialOKResult(s mux.Stream, d hub.DialRequest, sOpts ServeOptions, logger *slog.Logger) {
	if sOpts.DialResultFrames && d.AwaitResult {
		if werr := writeDialResultFrame(s, &hub.DialResultFrame{DialResult: hub.DialResultOK}); werr != nil {
			logger.Warn(logWriteDialFrameFail, "addr", d.Dial, "error", werr)
		}
	}
}

// handleE2ERelay 处理 e2e 多跳中继分支（X 是中间节点，Path="via-relay"）：
// 改写帧 Path 置空后写回出口连接（T 侧据此识别自己是对端并解密），再双向
// 泵送密文字节。X 全程不见明文（T1 红线：X 是纯字节泵）。
func handleE2ERelay(s mux.Stream, remote net.Conn, d hub.DialRequest, dialAddr string, sOpts ServeOptions, logger *slog.Logger) {
	logger.Info("端到端加密多跳中继（X 中间节点透传）", "addr", d.Dial, "dial", dialAddr, "path", dialAuditPath(d))
	// 改写帧：Path 置空（T 收到无 Path 的 e2e 帧 → 识别自己是对端并解密）。
	// 保留 Dial+E2E 标记（T 的 ServeE2EStream 需 e2e:true 才接受）。
	relayedMeta, merr := json.Marshal(hub.DialRequest{Dial: d.Dial, E2E: true})
	if merr != nil {
		logger.Warn("端到端多跳中继：序列化改写帧失败", "addr", d.Dial, "error", merr)
		writeDialErrorResult(s, d, sOpts, "序列化改写帧失败")
		return
	}
	if werr := writeLenFrameTo(remote, relayedMeta); werr != nil {
		logger.Warn("端到端多跳中继：写改写帧失败", "addr", d.Dial, "error", werr)
		writeDialErrorResult(s, d, sOpts, "写改写帧失败")
		return
	}
	// 记录拨号成功（与解密分支对称）：回 ok 结果帧后泵密文。
	writeDialOKResult(s, d, sOpts, logger)
	logger.Info("端到端多跳中继：出口拨号成功，开始泵密文", "addr", d.Dial, "remote", remote.RemoteAddr().String())
	pump(s, remote, pumpGracePeriod)
	logger.Info("端到端多跳中继：泵送结束", "addr", d.Dial)
}

// handleE2EDecrypt 处理端到端加密 dial 帧（X 是最终目标 T，Path 空）：先把
// 密文流经 E2EServe 回调解密为明文流，再 pump 解密流到 remote。fail-closed：
// e2e 帧但未装配 E2EServe → 告警 + 回错误结果帧（禁静默明文降级）。
func handleE2EDecrypt(ctx context.Context, remote net.Conn, do dialOut, sOpts ServeOptions) {
	if sOpts.E2EServe == nil {
		do.logger.Error("端到端加密帧但未装配 E2EServe——安全开关未生效，拒绝明文处理", "addr", do.d.Dial, "path", dialAuditPath(do.d))
		writeDialErrorResult(do.s, do.d, sOpts, "端到端加密未装配（E2EServe nil），拒绝处理")
		return
	}
	do.logger.Info("端到端加密出口拨号", "addr", do.d.Dial, "dial", do.dialAddr, "path", dialAuditPath(do.d))
	// 死锁修复（生产实证）：E2EServe（ECDH 握手）需要读对端握手字节，
	// 而对端（L）的握手字节经 hub 中继泵送——hub 在读到 ok 结果帧前
	// 不泵送（I27：200 语义 = 数据面就绪）。若先 E2EServe 后回帧，
	// 则 sg-t 等 L 握手 ↔ hub 等 sg-t 结果帧 = 死锁（12s 超时 504）。
	// 修复：拨号成功后**先回 ok 帧**（hub 立即 200 并泵送 L 握手字节），
	// 再 E2EServe 解密（此时握手字节已在流上可读）。握手在数据面，
	// 200 = 连接就绪（非数据面就绪），对 E2E 帧语义合理。
	writeDialOKResult(do.s, do.d, sOpts, do.logger)
	dec, derr := sOpts.E2EServe(ctx, do.s, sOpts.Identity, sOpts.Pins, do.meta)
	if derr != nil {
		do.logger.Warn("端到端解密失败", "addr", do.d.Dial, "error", derr, "path", dialAuditPath(do.d))
		writeDialErrorResult(do.s, do.d, sOpts, "端到端解密失败: "+derr.Error())
		return
	}
	defer dec.Close()
	do.logger.Info("端到端加密出口拨号成功，开始泵送", "addr", do.d.Dial, "remote", remote.RemoteAddr().String(), "path", dialAuditPath(do.d))
	pump(dec, remote, pumpGracePeriod)
	do.logger.Info("端到端加密出口泵送结束", "addr", do.d.Dial)
}

// handlePlainDial 处理普通（非 e2e）dial 帧：回 ok 结果帧后双向泵送明文流。
func handlePlainDial(s mux.Stream, remote net.Conn, d hub.DialRequest, sOpts ServeOptions, logger *slog.Logger) {
	writeDialOKResult(s, d, sOpts, logger)
	logger.Info("出口拨号成功，开始泵送", "addr", d.Dial, "remote", remote.RemoteAddr().String(), "path", dialAuditPath(d))
	pump(s, remote, pumpGracePeriod)
	logger.Info("出口泵送结束", "addr", d.Dial)
}

// handleUDPMap 处理 UDP 端口映射流（首帧 {"udp": addr}）：把该 mux 作为 UDP 数据报
// 通道（FrameDatagram）。收到数据报 → 转发到目标 UDP 地址（net.DialUDP 连接 socket）；
// 目标 UDP 响应 → SendDatagram 回传（flowID 0，单端口映射）。控制流关闭/mux 关闭时
// 停止（对端 sclient udp map 退出）。
//
// 安全边界：目标地址由对端指定（sclient udp map --remote），叶子作为 UDP 出口——
// 与 TCP dial 帧同属"出口模式"，由 mesh node 的 --dial-allow 语义约束；udp map 目标
// 地址应经调用方校验（sclient udp map 本地侧默认仅允许 --remote 指定地址）。
func handleUDPMap(ctx context.Context, m *mux.Mux, control mux.Stream, udpAddr string, dialPolicy func(string) (string, bool), logger *slog.Logger) {
	// 与 TCP dial 帧一致：目标须通过拨号策略（DialAllowed/NewServiceDialPolicy），
	// 防 --dial-allow 节点被任意 mesh 对端当任意内网 UDP 转发代理（SSRF）。
	// 策略返回实际应拨地址（主机名解析为 IP，防 DNS rebinding TOCTOU）。
	resolved, ok := dialPolicy(udpAddr)
	if !ok {
		logger.Warn("UDP 映射地址未通过拨号策略", "addr", udpAddr)
		return
	}
	dialAddr := resolved
	if dialAddr == "" {
		dialAddr = udpAddr
	}
	raddr, err := net.ResolveUDPAddr("udp", dialAddr)
	if err != nil {
		logger.Warn("UDP 映射目标地址非法", "addr", udpAddr, "error", err)
		return
	}
	// 用 ListenUDP + WriteToUDP（非连接 socket）：目标从不同源端口/IP 回包的协议
	// （TFTP/游戏协议/多 A 记录）也能收到响应；转发时显式写目标地址。
	conn, err := net.ListenUDP("udp", nil)
	if err != nil {
		logger.Warn("UDP 映射监听失败", "error", err)
		return
	}
	logger.Info("UDP 端口映射就绪", "target", udpAddr, "local", conn.LocalAddr().String())

	udpServe(ctx, m, control, conn, raddr, logger)
}

// udpServe 承载 UDP 映射转发的数据面生命周期：启动读协程、挂数据报 handler
// （newUDPForwardHandler 异步写目标）、等待控制流 EOF 后停止转发并关闭。
// 并发读+写：读协程收目标响应 → SendDatagram 回传；数据报 handler 异步写目标。
// conn.Read / conn.WriteToUDP / conn.Close 并发安全（net.UDPConn 实现 net.Conn
// 与 net.PacketConn，二者文档均明确可并发调用方法，且 Close 会解除阻塞中的
// Read/Write），故无需任何互斥量。读用 1s deadline 周期性让出给 stop。
func udpServe(ctx context.Context, m *mux.Mux, control mux.Stream, conn *net.UDPConn, raddr *net.UDPAddr, logger *slog.Logger) {
	stop := make(chan struct{})
	udpDone := make(chan struct{})
	go func() {
		defer close(udpDone)
		defer func() {
			_ = conn.Close()
		}()
		udpReadLoop(m, conn, stop, logger)
	}()

	m.SetDatagramHandler(newUDPForwardHandler(conn, raddr, logger, m, udpForwardMaxInFlight))
	defer func() { m.SetDatagramHandler(nil) }()

	// 控制流读到 EOF（对端 sclient udp map 退出）→ 停止转发。
	var one [1]byte
	_, _ = control.Read(one[:])
	_ = ctx
	// 先清 handler（不再写 conn）→ 通知读协程停止 → conn 在其 defer 内关闭。
	m.SetDatagramHandler(nil)
	close(stop)
	<-udpDone
	// 用 Abort（非阻塞）放弃控制流，与 H1 对称：Close 经 writeCh 发 FrameClose，极端
	// 场景（writeCh 满且 s.done 未关）会永久阻塞该 Serve goroutine。
	_ = control.Abort()
}

// udpReadLoop 从 UDP conn 循环读数据报并 SendDatagram 回传对端（flowID 0）。
// 读用 1s deadline 周期性让出给 stop（无响应时也检查关停；无忙等）。瞬时错误
// 丢弃继续；拥塞丢包/超限继续；读错误 / mux 关闭时退出。
func udpReadLoop(m *mux.Mux, conn *net.UDPConn, stop chan struct{}, logger *slog.Logger) {
	buf := make([]byte, mux.MaxDatagramPayload)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		n, rerr := conn.Read(buf)
		if rerr != nil {
			// 判定读错误：需终止循环（true）或丢弃该数据报继续（false）。
			if udpReadError(rerr, stop, logger) {
				return
			}
			continue
		}
		if serr := m.SendDatagram(0, buf[:n]); serr != nil {
			// 拥塞丢弃/超限（UDP 语义）→ 继续；mux 关闭 → 退出。
			if errors.Is(serr, mux.ErrDatagramDrop) || errors.Is(serr, mux.ErrDatagramTooLarge) {
				continue
			}
			return
		}
	}
}

// udpReadError 判定 UDP 读错误是否应终止读取循环（返回 true = 退出）。
// 超时：stop 已关闭 → 退出；否则丢弃该次超时继续（1s deadline 让出给 stop）。
// 瞬时错误（ICMP 拒绝/重置/超长/路由不可达）→ 丢弃继续（防恶意对端一击击穿）。
// 其余错误 → 终止。
func udpReadError(rerr error, stop <-chan struct{}, logger *slog.Logger) bool {
	var ne *net.OpError
	if errors.As(rerr, &ne) && ne.Timeout() {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	if isUDPMomentaryErr(rerr) {
		logger.Debug("UDP 读瞬时错误（丢弃）", "error", rerr)
		return false
	}
	return true
}

// isUDPMomentaryErr 判断 UDP 读错误是否为瞬时（目标 ICMP 拒绝/重置、超长、路由不可达）
// ——此类错误应丢弃该数据报并继续，而非终止整个映射（防恶意对端一击击穿）。
func isUDPMomentaryErr(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EMSGSIZE) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH)
}

// udpForwardMaxInFlight 是 UDP 出口的同时在途写上限（信号量容量）。
//
// 取值依据：与 cmd/sclient/udp.go 的 udp map 出口同值（64）——两个方向共享同一套
// 「信号量 + goroutine」约定，不自行发明第三套。内存上界：64 × MaxDatagramPayload
// ≈ 4 MiB 单个映射峰值（信号量饱和即丢弃，不会更大）。
const udpForwardMaxInFlight = 64

// udpWriter 是 UDP 出口**写路径**的最小接口（*net.UDPConn 实现）：只含转发真正用到的
// WriteToUDP，免得测试替身为无关方法写空壳。
//
// 抽成接口的唯一目的是让「写者阻塞时不得停摆 mux readLoop」这条性质可以被**确定性**测试
// （注入阻塞写的替身）；生产只传 *net.UDPConn。
type udpWriter interface {
	WriteToUDP(b []byte, addr *net.UDPAddr) (int, error)
}

// newUDPForwardHandler 构造 FrameDatagram 处理函数：把数据报**异步入队**写向 UDP 出口。
//
// 为何必须异步（2026-09-16 审计确认的同源阻塞口①）：该 handler 由 mux readLoop **同步**
// 调用，而 readLoop 是单 goroutine 串行处理所有帧 —— 原先在 handler 里
// **同步** `conn.WriteToUDP(...)`，一旦 UDP 出口变慢/卡住（对端不消费、
// 内核发送缓冲打满），整个 mux 的 readLoop 停摆：其它流一律不推进，本侧也读不到对端 Pong，
// 最终被自己的 pingLoop 以 90s 心跳超时拆掉整条连接（含其它健康流）。
// 现采用与 sclient udp map 出口相同的「信号量 + goroutine」，语义：
//
//   - 信号量饱和 ⇒ **丢弃该数据报**（UDP 语义：背压自然丢包）并计数 + Debug 日志，
//     **绝不阻塞 readLoop**；
//   - 写失败 ⇒ Debug 日志丢弃（保持既有行为：超限/瞬时写失败不终止映射）；
//   - data 来自 mux.DecodeFrame 的独立拷贝（见 frame.go），交 goroutine 安全。
//
// 已知偏差（如实记录）：① 多个并发写在途时不保证同一 flow 的数据报到达序 —— UDP 本身不保证
// 有序，且 cmd/sclient/udp.go 的对称实现同样如此（保持一致）；若要严格保序需改为「单一写协程
// + 有界队列」，属另一片。② 在途写不再与关闭/其它写串行化（异步后若仍持锁，就把并发写退化成
// 串行并需要等待慢写，与异步初衷相反 ⇒ 与该锁一并删除）⇒ 映射拆除时可能在途数据报被新 Close
// 打断，表现为 Debug 日志的写失败；net.UDPConn 的并发 Close/Write 是安全的（不会 panic），
// 且此时映射已废弃，丢包符合 UDP 语义。
//
// maxInFlight ≤ 0 时用 udpForwardMaxInFlight。参数化（而非直接引用常量）是为了让饱和行为可被
// 确定性测试（注入小容量），与仓内其它「参数注入代替包级变量」的做法一致。
func newUDPForwardHandler(egress udpWriter, raddr *net.UDPAddr, logger *slog.Logger, m *mux.Mux, maxInFlight int) mux.DatagramHandler {
	if maxInFlight <= 0 {
		maxInFlight = udpForwardMaxInFlight
	}
	sem := make(chan struct{}, maxInFlight)
	return func(flowID uint32, data []byte) {
		select {
		case sem <- struct{}{}:
		default:
			// 饱和：丢弃（UDP 语义）。计数上报到 mux 指标，让丢包在 /metrics 可见。
			if m != nil {
				m.Metrics().DatagramHandlerDrops.Add(1)
			}
			logger.Debug("UDP 转发在途写已满（丢弃该数据报）", "flow", flowID, "max_in_flight", maxInFlight)
			return
		}
		go func() {
			defer func() { <-sem }()
			if _, werr := egress.WriteToUDP(data, raddr); werr != nil {
				// 超限/瞬时写失败：丢弃该数据报（防恶意超长数据报终止映射）。
				logger.Debug("UDP 转发失败（丢弃该数据报）", "error", werr)
			}
		}()
	}
}

// serveHTTP 处理隧道 HTTP 中继流（metadata 已解析）。
//
// 安全边界（I20）：req.URL 是不可信输入，绝不能与 localAddr 直接拼接——否则
// 攻击者可注入 `@evil.com:443/x` 劫持 URL 的 Host/Userinfo，把叶子变成不受限
// HTTP 代理（SSRF）。这里固定用 url.Parse(localAddr) 得到 base，只把请求的相对
// 路径 / query 覆盖到 base 的字段上，从不拼接原始字符串；绝对 URL、带 host、
// 带 userinfo、带 opaque 的请求一律拒绝（返回 400）。
func serveHTTP(ctx context.Context, s mux.Stream, localAddr string, req tunnel.Request, httpClient *http.Client, logger *slog.Logger) {
	if httpClient == nil {
		// S29 防御性兜底：不落 http.DefaultClient（硬规则——共享连接池被外部
		// CloseIdleConnections 会打断在途请求）。统一 netutil.IsolatedTransport
		// （Clone 基座保留默认调校 + TLSClientConfig nil）。
		httpClient = httpc.NewHTTPClient(httpc.Options{Transport: netutil.DefaultTransport()})
	}
	base, err := url.Parse(localAddr)
	if err != nil || base.Scheme == "" || base.Host == "" {
		logger.Warn("本地服务地址无效", "localAddr", localAddr)
		writeErrorResponse(s, http.StatusInternalServerError)
		return
	}
	rel, err := url.Parse(req.URL)
	if err != nil || rel.IsAbs() || rel.Host != "" || rel.User != nil || rel.Opaque != "" {
		// 仅允许相对路径；绝对 URL / host / userinfo / opaque 一律拒绝（防 SSRF host 劫持）。
		logger.Warn("拒绝非法中继 URL（仅允许相对路径）", "url", req.URL)
		writeErrorResponse(s, http.StatusBadRequest)
		return
	}
	base.Path = rel.Path
	base.RawPath = rel.RawPath // 保留原始转义（如 %2F 与 Path 语义一致）
	base.RawQuery = rel.RawQuery
	base.Fragment = "" // Fragment 不随请求发送
	forwardURL := base.String()

	// body 处理：仅对允许带 body 的方法把流 s 作为请求体（NopCloser 避免
	// http.Client 读完 body 后 Close(s) 关掉整条 mux 流）。GET/HEAD 等无 body
	// 方法不设 body，否则 http.Client 会尝试读 s 到 EOF 干扰协议。
	var bodyReader io.Reader
	if methodAllowsBody(req.Method) {
		bodyReader = io.NopCloser(s)
	}
	localReq, err := http.NewRequestWithContext(ctx, req.Method, forwardURL, bodyReader) //nolint:gosec // G704: SSRF is intentional (relay proxy)
	if err != nil {
		return
	}
	for k, v := range req.Headers {
		localReq.Header.Set(k, v)
	}

	resp, err := httpClient.Do(localReq)
	if err != nil {
		logger.Warn("转发到本地失败", "path", req.URL, "error", err)
		return
	}
	defer resp.Body.Close()

	// 回写响应 metadata + body（stream 直达，不缓冲）
	respMeta := tunnel.Response{
		Proto:         "HTTP/1.1",
		Status:        resp.StatusCode,
		Headers:       resp.Header,
		ContentLength: resp.ContentLength,
	}
	respMetaJSON, _ := json.Marshal(respMeta)
	lenBuf := make([]byte, 4)
	binary.BigEndian.PutUint32(lenBuf, uint32(len(respMetaJSON)))
	// 元数据帧长度可变（本地服务的响应头可能很大），必须循环写足：mux 流短写时
	// 直接忽略 n 会让元数据与后续 body 错位（协议损坏）。小帧之所以"看起来没事"
	// 只是因为通常远小于 64 KB 窗口，不是语义上安全。
	_ = writeFull(s, lenBuf)
	_ = writeFull(s, respMetaJSON)
	// 数据面用 iostream.CopyFull 而非 io.Copy：mux.Stream.Write 窗口受限短写时
	// io.Copy 会返回 io.ErrShortWrite 并**提前结束**，本调用点丢弃返回值即静默截断
	// （与 tunnel 明文分支同源缺陷）。CopyFull 循环写足；返回的错误只可能是写失败
	// （对端已关流，非短写），按同函数其它写入点的既有约定不处理。
	_, _ = iostream.CopyFull(s, resp.Body)
}

// writeErrorResponse 向流回写一个错误 HTTP 响应 metadata（无 body，ContentLength=0）。
// 协议与 serveHTTP 成功路径一致：[4B BE len][tunnel.Response JSON]。
func writeErrorResponse(s mux.Stream, status int) {
	respMeta := tunnel.Response{
		Proto:   "HTTP/1.1",
		Status:  status,
		Headers: http.Header{},
	}
	respMetaJSON, _ := json.Marshal(respMeta)
	lenBuf := make([]byte, 4)
	binary.BigEndian.PutUint32(lenBuf, uint32(len(respMetaJSON)))
	_, _ = s.Write(lenBuf)
	_, _ = s.Write(respMetaJSON)
}

// writeLenFrameTo 在 w 上写 [4B 大端长度][payload] 帧（与 mesh 包 writeLenFrame 同构，
// 透传改写帧用）。用 writeFull 循环写足，防 mux 流短写截断。
func writeLenFrameTo(w io.Writer, payload []byte) error {
	lenBuf := make([]byte, 4)
	binary.BigEndian.PutUint32(lenBuf, uint32(len(payload)))
	if err := writeFull(w, lenBuf); err != nil {
		return err
	}
	return writeFull(w, payload)
}

// writeDialResultFrame 向流回写拨号结果帧 [4B len][{"dial_result":...}]（I27）。
// 协议与 dial 帧一致：[4B big-endian length][JSON]。仅当 ServeOptions.DialResultFrames
// 为 true 时调用；webrtc 直连（p2p listen）不写结果帧，避免污染数据流。
func writeDialResultFrame(s mux.Stream, result *hub.DialResultFrame) error {
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	lenBuf := make([]byte, 4)
	binary.BigEndian.PutUint32(lenBuf, uint32(len(b)))
	if err := writeFull(s, lenBuf); err != nil {
		return err
	}
	return writeFull(s, b)
}

// writeFull 循环写满整个 buf，处理流的部分写（mux 流在发送窗口小于 buf 长度时
// 返回 n<len 的短写）。
//
// 适用范围订正（曾被证伪的旧注释「仅用于小帧；数据面泵送用 io.Copy」）：**数据面
// 泵送同样不能用 io.Copy**——mux 流的短写会让 io.Copy 返回 io.ErrShortWrite 并提前
// 停止，把截断当正常结束。数据面统一用 iostream.CopyFull（循环写足）或 iostream.Pump
// （双向泵送，内部即 CopyFull）。本函数负责小帧（长度前缀 + 元数据）；两种场景都
// 不得退回 io.Copy。
func writeFull(w io.Writer, buf []byte) error {
	for len(buf) > 0 {
		n, err := w.Write(buf)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		buf = buf[n:]
	}
	return nil
}

// methodAllowsBody 报告 HTTP 方法是否允许携带请求体。
// 仅对允许 body 的方法把隧道流作为请求体；GET/HEAD 等无 body 方法不设 body，
// 否则 http.Client 会尝试读流到 EOF，干扰后续响应写入。
// 注意：DELETE/OPTIONS 语义上可携带 body（RFC 7231），一并纳入，否则 body 字节
// 会残留在流上被静默丢弃；不加入 GET/HEAD 以防御"客户端不 CloseWrite"的非一致场景。
func methodAllowsBody(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

// pump 双向泵送：mux 流 <-> TCP socket。
// 委托 pkg/iostream.Pump（C1 范本：CloseWrite 半关闭传播 + 宽限期 + 超时强制关闭；
// ForceClose 对 mux.Stream 优先 Abort，保留 P0-3 修复）。
func pump(s io.ReadWriteCloser, remote net.Conn, grace time.Duration) {
	iostream.Pump(s, remote, grace)
}

// DialAllowed 限制出口模式可拨号的目标（最小授权）。
// 仅允许公网目标：IP 必须是全局单播（排除回环/私有/链路本地/多播）。
// 主机名解析后**所有**解析出的 IP 都必须是公网才放行，并返回解析后的
// IP:port 供实际拨号（防 DNS rebinding TOCTOU）。
func DialAllowed(addr string) (string, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ipAllowed(ip) {
			return "", false
		}
		// IPv6 必须加方括号，否则 "2606::1:443" 无法被 SplitHostPort / DialTimeout 解析。
		return net.JoinHostPort(ip.String(), port), true
	}
	// 主机名：所有解析出的 IP 都必须公网才放行；返回第一个解析 IP 供拨号
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return "", false
	}
	var dialIP net.IP
	for _, ip := range ips {
		if !ipAllowed(ip) {
			return "", false
		}
		if dialIP == nil {
			dialIP = ip
		}
	}
	return net.JoinHostPort(dialIP.String(), port), true
}

// NewDialPolicy 构造出口拨号策略：默认按 DialAllowed（仅公网），
// 额外放行调用方显式指定的 CIDR 网段（如 192.168.0.0/16 允许内网服务）。
// 主机名目标解析后**所有**解析 IP 都必须公网或命中白名单才放行；
// 返回解析后的 IP:port 供实际拨号（防 DNS rebinding TOCTOU）。
func NewDialPolicy(allowCIDRs []string) func(string) (string, bool) {
	nets := make([]*net.IPNet, 0, len(allowCIDRs))
	for _, c := range allowCIDRs {
		if _, n, err := net.ParseCIDR(c); err == nil {
			nets = append(nets, n)
		} else {
			// 非法 CIDR 静默丢弃会导致对应网段被拒，排障困难——显式告警。
			slog.Warn("忽略非法 CIDR", "cidr", c, "error", err)
		}
	}
	return func(addr string) (string, bool) {
		return dialPolicyResolve(addr, nets)
	}
}

// dialPolicyResolve 实现 NewDialPolicy 返回的拨号策略判定：所有解析出的 IP 都
// 必须公网或命中白名单 CIDR 才放行，并返回解析后的 IP:port 供实际拨号
// （防 DNS rebinding TOCTOU）。
func dialPolicyResolve(addr string, nets []*net.IPNet) (string, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return "", false
	}
	ips := resolveDialIPs(host)
	if len(ips) == 0 {
		return "", false
	}
	dialIP, ok := firstAllowedIP(ips, nets)
	if !ok {
		return "", false
	}
	return net.JoinHostPort(dialIP.String(), port), true
}

// resolveDialIPs 解析目标 host 为候选 IP 列表：纯 IP 原样；主机名全部解析（DNS
// rebinding TOCTOU 由 firstAllowedIP 的「全部放行才放行」闭合）。
func resolveDialIPs(host string) []net.IP {
	ips := []net.IP{}
	if ip := net.ParseIP(host); ip != nil {
		ips = append(ips, ip)
	} else if resolved, rerr := net.LookupIP(host); rerr == nil {
		ips = append(ips, resolved...)
	}
	return ips
}

// firstAllowedIP 判定是否**所有**解析出的 IP 都公网或命中白名单 CIDR（任一不允许
// 则整体拒绝），并返回首个放行 IP 供拨号。
func firstAllowedIP(ips []net.IP, nets []*net.IPNet) (net.IP, bool) {
	var dialIP net.IP
	for _, ip := range ips {
		allowed := ipAllowed(ip) // 公网放行
		if !allowed {
			for _, n := range nets {
				if n.Contains(ip) {
					allowed = true
					break
				}
			}
		}
		if !allowed {
			return nil, false // 任一 IP 不允许则整体拒绝
		}
		if dialIP == nil {
			dialIP = ip
		}
	}
	return dialIP, true
}

// NewServiceDialPolicy 构造出口拨号策略：先对节点自身宣告的服务地址做
// 精确字符串匹配放行，否则回落 NewDialPolicy(allowCIDRs) 的既有逻辑
// （公网 + 白名单 CIDR）。
//
// 命中宣告地址时：
//   - 纯 IP 宣告 → 返回同一 IP:port（IPv6 自动补方括号）；
//   - 主机名宣告 → 解析一次并返回解析后的 IP:port（消除拨号时二次解析的
//     DNS rebinding TOCTOU）。
//
// 最小授权：仅精确放行操作者显式宣告的 host:port 对；未宣告的 loopback/
// 私有地址仍被拒绝。dial 帧地址与宣告地址完全一致时（mesh connect 用
// MeshServices 返回的 addr 原样拨号）命中；其他拼写（如 localhost vs
// 127.0.0.1）不会命中，避免绕过白名单。
func NewServiceDialPolicy(allowCIDRs, serviceAddrs []string) func(string) (string, bool) {
	base := NewDialPolicy(allowCIDRs)
	exact := make(map[string]struct{}, len(serviceAddrs))
	for _, a := range serviceAddrs {
		exact[a] = struct{}{}
	}
	return func(addr string) (string, bool) {
		if _, ok := exact[addr]; ok {
			// 命中宣告地址：仍需 host:port 合法，避免拨号畸形地址。
			host, port, err := net.SplitHostPort(addr)
			if err != nil || port == "" {
				return "", false
			}
			if ip := net.ParseIP(host); ip != nil {
				// 纯 IP 宣告：原样放行（JoinHostPort 对 IPv6 补方括号）。
				return net.JoinHostPort(ip.String(), port), true
			}
			// 主机名宣告：此处解析一次并返回解析后的 IP:port（消除 Serve 在
			// 拨号时二次解析的 DNS rebinding TOCTOU）。注意：返回串不再等于
			// 原宣告地址，调用方按返回串拨号。
			ips, lerr := net.LookupIP(host)
			if lerr != nil || len(ips) == 0 {
				return "", false
			}
			return net.JoinHostPort(ips[0].String(), port), true
		}
		return base(addr)
	}
}

// ipAllowed 委托 tunnel.EgressAllowedIP（单一策略实现）：默认仅公网单播，
// 拒绝回环/私网/链路本地/CGNAT/组播/保留段。
func ipAllowed(ip net.IP) bool {
	return tunnel.EgressAllowedIP(ip)
}
