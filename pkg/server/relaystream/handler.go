// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package relaystream

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/pkg/iostream"
	"github.com/cocomhub/sproxy/pkg/server/federation"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"

	"github.com/cocomhub/sproxy/pkg/api"
)

// relayStreamDialResultTimeout 是 hub 等待叶子拨号结果帧的超时（I27）。
// 取略大于叶子 net.DialTimeout（10s）的值，避免「慢但成功」的拨号被误判 504；
// 叶子崩溃/旧叶子不回帧时，超时后回 504。
const relayStreamDialResultTimeout = 12 * time.Second

// relayStreamGrace 是中继流泵送一方向完成后的半关闭宽限期（P0-4）。
// 与叶子/客户端 pump 的 pumpGracePeriod（60s）对齐：宽限期内另一方向应完成
// 半关闭收尾（在途响应读回）；超时视为对端非合作，强制关闭释放，防
// goroutine/FD 泄漏。
const relayStreamGrace = 60 * time.Second

// relayStreamIdleTimeout 是中继流 200 后无任何数据流量的空闲超时（P1-9）。
// 取 15 分钟：远大于正常交互/SSH keepalive 间隔，同时防止"拿到 200 后不发"的
// 客户端无限期占用叶子出站 FD 与 mux 流。
const relayStreamIdleTimeout = 15 * time.Minute

// maxDialResultFrameBytes 是拨号结果帧（[4B len][JSON]）的 JSON 部分长度上限。
const maxDialResultFrameBytes = 4096

// MaxRelayPathBytes 是跨 hub 转发路径头 X-Relay-Path 的最大字节数。
// 防头部放大：恶意客户端可发 MB 级路径头让本 hub 原样写回对端（对端仅靠
// max_header_bytes 兜底）；超限直接拒绝（fail-closed，不截断静默放行）。
const MaxRelayPathBytes = 64 << 10 // 64 KiB

type RelayStreamRequest = api.RelayStreamRequest

// RelayStreamHandler 通过 hub 路由表把一条 HTTP 请求升级为到目标叶子的双向字节流，
// 实现任意 TCP（SSH/长连接）中继。
//
// 跨 hub 联邦（B）：目标节点在本 hub 路由表未命中时，若配置了联邦转发器
// （SetFederation），把请求转发到上报该节点的对端 hub（A→hub1→hub2→B 链式中继）。
// 转发链有防环机制（跳数上限 + 路径回源拒绝，见 federation.FederationForwarder.Forward）。
type RelayStreamHandler struct {
	routeTable *hub.MeshRouteTable
	logger     *slog.Logger
	// idleTimeout 是中继流 200 后无任何数据流量的空闲超时（P1-9）；0 表示不启用。
	// 防"拿到 200 后不发"的客户端无限期占用叶子出站 FD 与 mux 流。
	idleTimeout time.Duration
	// forwarder 是跨 hub 中继转发器（nil = 不启用联邦转发，目标未本地命中即 404）。
	// 由 SetFederation 装配（Handlers.SetFederationClient 注入联邦客户端时联动）。
	forwarder *federation.FederationForwarder
	// metrics 记录中继建链（含 e2e 标签；nil 安全）。
	metrics *metrics.Metrics
	// dialResultTimeout 是等待叶子拨号结果帧的时限（默认 relayStreamDialResultTimeout）。
	// 做成**实例字段**（构造期赋值）而非包级可变量：测试需要注入短时限来验证
	// 「超时 ⇒ 504」分支，而包级 seam 会在并发用例间互相篡改（AGENTS 7b）。
	dialResultTimeout time.Duration
}

// NewRelayStreamHandler 创建流中继处理器。
// 本包自带的文案与 helper（R6：server 作用域包不得 import 装配根）。
//
// 逐字与装配层 errors.go / auth.go 同值；对外 JSON 契约只取决于字段名与文案，
// 与 Go 类型无关（`relaystream_test.go` 锁定字面量）。
const (
	errMsgHubNotEnabled = "hub 未启用"
	msgBadRequest       = "请求体校验失败"
)

// response 是本域通用回包体（字段名与装配层 UploadResponse 一致）。
type response struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

func New(rt *hub.MeshRouteTable, logger *slog.Logger) *RelayStreamHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &RelayStreamHandler{routeTable: rt, logger: logger, idleTimeout: relayStreamIdleTimeout,
		dialResultTimeout: relayStreamDialResultTimeout}
}

// SetMetrics 注入指标记录器（nil = 不记录）。
func (h *RelayStreamHandler) SetMetrics(m *metrics.Metrics) {
	h.metrics = m
}

// SetFederation 装配/清除跨 hub 联邦转发器。fc 为 nil 时清除（目标未本地命中即 404）。
// hubID 是本 hub 身份（防环路径记录用，通常为 config hub.node_id；为空不追加路径条目）。
// 由 Handlers.SetFederationClient 在注入联邦客户端时联动调用，保证跨 hub 转发
// 与节点表联邦候选合并同步启用。
//
// 并发约束：仅启动期装配调用（root.go 装配后即固定）；运行期重载不支持，
// h.forwarder 字段无锁（与 Handlers.fedClient/dht 同模式）。
func (h *RelayStreamHandler) SetFederation(fc *hub.FederationClient, hubID string) {
	if fc == nil {
		h.forwarder = nil
		return
	}
	h.forwarder = federation.NewFederationForwarder(fc, hubID, federation.DefaultRelayMaxHops, h.logger)
}

// validateRelayAddr 对中继目标地址做语法级校验（I26）：必须是 host:port 格式，
// 端口为 1-65535 数值，且不含 @ / 协议分隔符 / 控制字符。
// 仅做输入卫生（fail-fast，开流前拦截畸形输入，省 mux 流与叶子资源），
// 不限制回环/私网——叶子侧 DialPolicy 是最终安全边界。
func validateRelayAddr(addr string) error {
	if addr == "" {
		return errors.New("addr 为空")
	}
	if strings.Contains(addr, "@") {
		return errors.New("addr 不能包含 @")
	}
	if strings.Contains(addr, "://") {
		return errors.New("addr 不能包含协议分隔符")
	}
	for i := 0; i < len(addr); i++ {
		if c := addr[i]; c < 0x20 || c == 0x7f {
			return errors.New("addr 包含控制字符")
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" {
		return errors.New("addr 必须是 host:port 格式")
	}
	p, perr := strconv.ParseUint(port, 10, 16)
	if perr != nil || p == 0 {
		return errors.New("addr 端口必须是 1-65535 的数值")
	}
	return nil
}

// relayDialFrame 根据请求构造发给叶子的 dial 帧（hub-relay-e2e 设计）：
//   - 普通（E2E=false）：{dial, await_result, path:via-relay}（零回归，I27 回帧）；
//   - E2E=true, Path=""：{dial, e2e:true}——叶子作为 T 解密（直连目标）；
//   - E2E=true, Path="via-relay"：{dial, e2e:true, path:via-relay}——叶子作为 X 透传。
//
// E2E 帧同样带 AwaitResult（叶子解密/透传后回 ok 帧，200 语义=数据面就绪）。
func relayDialFrame(req RelayStreamRequest) hub.DialRequest {
	frame := hub.DialRequest{Dial: req.Addr, AwaitResult: true, Path: "via-relay"}
	if req.E2E {
		frame.E2E = true
		frame.Path = req.Path // 空 = 直连 T；via-relay = X 透传
	}
	return frame
}

// writeRelayDialFrame 在 mux 流上写入 [4B len][JSON] dial 帧，处理部分写（S37）：
// mux 流在发送窗口小于帧长时返回 n<len 的短写，n<len 且 err==nil 视为错误。
func writeRelayDialFrame(stream mux.Stream, head []byte) error {
	lenBuf := make([]byte, 4)
	binary.BigEndian.PutUint32(lenBuf, uint32(len(head)))
	for _, b := range [][]byte{lenBuf, head} {
		n, err := stream.Write(b)
		if err != nil {
			return err
		}
		if n != len(b) {
			return fmt.Errorf("短写: wrote %d of %d 字节", n, len(b))
		}
	}
	return nil
}

// readDialResultFrame 从 mux 流读取叶子拨号结果帧 [4B len][DialResultFrame JSON]（I27）。
// 必须在 goroutine 中调用（mux.Stream 无 deadline），由调用方 select 超时/取消。
func readDialResultFrame(stream mux.Stream, result *hub.DialResultFrame) error {
	lenBuf := make([]byte, 4)
	if _, err := io.ReadFull(stream, lenBuf); err != nil {
		return err
	}
	metaLen := binary.BigEndian.Uint32(lenBuf)
	if metaLen == 0 || metaLen > maxDialResultFrameBytes {
		return fmt.Errorf("非法结果帧长度: %d", metaLen)
	}
	meta := make([]byte, metaLen)
	if _, err := io.ReadFull(stream, meta); err != nil {
		return err
	}
	return json.Unmarshal(meta, result)
}

// ServeHTTP 处理中继流请求：
//  1. 解析 RelayStreamRequest（含 addr 语法校验 I26 / routeTable nil 守卫 S34）
//  2. 查找目标叶子 mux
//  3. 在目标 mux 上 Open 一条流，写入 DialRequest 首帧（短写防护 S37）
//  4. 带超时读叶子拨号结果帧（I27）：ok → 升级原始 TCP 并回 200；error/EOF → 502；
//     超时 → 504
//  5. 双向 iostream.CopyFull（收尾用 Abort 非阻塞关闭 I28；不得用 io.Copy，见下）
//
// 叶子侧（sclient relay start / portal）在收到 DialRequest 后向 addr 发起出站
// net.Dial，随后把远程流与本地 socket 双向泵送。仅 relay start 模式回结果帧；
// webrtc 直连（p2p listen）不回帧，因此经 webrtc 直连的 hub 读帧会超时 504——
// 该路径本就不经本 handler（mesh webrtc 直连由客户端直接写 dial 帧）。
func (h *RelayStreamHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// P1-10：用 MaxBytesReader 而非 io.LimitReader——后者把超大请求体静默截断，
	// 前 1MiB 内合法 JSON 照样 200 且开始真实拨号（调用方依赖 400/413 拒绝会失察）。
	// MaxBytesReader 超限时 json.Decode 报 *http.MaxBytesError → 413（对齐
	// signaling_handlers.go 的 S41 语义）。
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req RelayStreamRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		h.respondDecodeError(w, err)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err != nil {
			h.respondDecodeError(w, err)
			return
		}
		http.Error(w, "请求体含多余内容", http.StatusBadRequest)
		return
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		httpjson.Send(w, http.StatusBadRequest, response{Success: false, Message: msgBadRequest})
		return
	}
	if code, body, ok := validateRelayRequest(req); !ok {
		http.Error(w, body, code)
		return
	}
	// S34：routeTable nil 防护（与 hubNodesHandler 等守卫一致）。
	if h.routeTable == nil {
		http.Error(w, errMsgHubNotEnabled, http.StatusNotFound)
		return
	}

	targetMux := h.routeTable.Lookup(hub.NodeID(req.Target))
	if targetMux == nil {
		// 本 hub 路由表未命中 → 尝试跨 hub 联邦转发（目标节点注册在远程 hub）。
		// 未配置转发器时走 404（与旧行为一致）。
		h.serveForwarded(w, r, req)
		return
	}
	// M-9 路由面隔离：目标节点必须与调用方同 mesh，跨 mesh 目标对外不可见（404 防节点存在性探测）。
	if targetInfo, ok := h.routeTable.LookupInfo(hub.NodeID(req.Target)); ok && targetInfo.Mesh != meshFromRequest(r) {
		h.logger.Warn("流中继目标节点跨 mesh，拒绝", "target", req.Target, "mesh", targetInfo.Mesh)
		http.Error(w, fmt.Sprintf("目标节点 %s 未找到", req.Target), http.StatusNotFound)
		return
	}

	// 在目标 mux 上打开一条流并写入 dial 指令首帧；Open 受 relayStreamDialResultTimeout
	// 约束（目标叶子若「已注册但不读」其底层传输写阻塞，Open 也能有限时间内失败回 502）。
	stream, ok := h.openRelayStream(w, r, targetMux, req)
	if !ok {
		return
	}
	// 保留 Close() 以便提前失败路径向叶子发 FrameClose 通知；收尾/超时路径显式调
	// Abort() 后，此处的 Close() 因 done 已关闭而立即返回（非阻塞）。
	defer stream.Close()

	// I27：写 200 前带超时读叶子拨号结果帧，使 200 语义变为「数据面就绪」。
	if !h.awaitRelayDialResult(w, r, stream, req) {
		return
	}
	// 建链成功：记指标（e2e 标签让「是否真的走了端到端加密」可观测，禁静默降级）。
	h.metrics.RecordMeshDialE2E("relay", req.Target, "", req.Path, false, req.E2E)
	if req.E2E {
		h.logger.Debug("中继流已建立（端到端加密）", "target", req.Target, "path", req.Path)
	} else {
		h.logger.Debug("中继流已建立（明文中继）", "target", req.Target)
	}

	// 升级为原始 TCP 流，做双向泵送（客户端连接 <-> 中继流）。
	h.upgradeAndPump(w, r, stream)
}

// respondDecodeError 处理请求体解码失败（区分 MaxBytesError → 413 与其它 → 400）。
func (h *RelayStreamHandler) respondDecodeError(w http.ResponseWriter, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		http.Error(w, "中继请求体过大", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, fmt.Sprintf("解析请求失败: %v", err), http.StatusBadRequest)
}

// validateRelayRequest 校验请求体合法性（target/addr/type/addr 语法）。
// 返回 (httpStatusCode, 响应体, ok)；ok=false 表示校验未通过。
func validateRelayRequest(req RelayStreamRequest) (int, string, bool) {
	if req.Target == "" || req.Addr == "" {
		return http.StatusBadRequest, "缺少 target 或 addr", false
	}
	if req.Type != "tcp" {
		return http.StatusBadRequest, fmt.Sprintf("不支持的 type: %q", req.Type), false
	}
	// I26：开流前做 addr 语法校验（fail-fast），避免畸形地址白占 mux 流与叶子资源。
	if err := validateRelayAddr(req.Addr); err != nil {
		return http.StatusBadRequest, fmt.Sprintf("非法 addr: %v", err), false
	}
	return 0, "", true
}

// openRelayStream 在目标 mux 上打开一条流并写入 dial 指令首帧（短写防护 S37）。
// 返回 (stream, ok)；ok=false 时已写错误响应且流已关闭。
func (h *RelayStreamHandler) openRelayStream(w http.ResponseWriter, r *http.Request, targetMux *mux.Mux, req RelayStreamRequest) (mux.Stream, bool) {
	// Open 受 relayStreamDialResultTimeout 约束：目标叶子若「已注册但不读」其底层
	// 传输写阻塞（TCP 传输 Send 同步写、持锁最长 60s），Open 也能在有限时间内失败
	// 回 502，而非静默挂起（WS 的 Send 异步入队不受此影响，超时仅兜底）。
	openCtx, openCancel := context.WithTimeout(r.Context(), h.dialResultTimeoutOrDefault())
	defer openCancel()
	stream, err := targetMux.Open(openCtx)
	if err != nil {
		h.logger.Error("打开流中继流失败", "target", req.Target, "error", err)
		http.Error(w, fmt.Sprintf("打开流失败: %v", err), http.StatusBadGateway)
		return nil, false
	}

	head, merr := json.Marshal(relayDialFrame(req))
	if merr != nil {
		_ = stream.Close()
		http.Error(w, fmt.Sprintf("序列化 dial 指令失败: %v", merr), http.StatusInternalServerError)
		return nil, false
	}
	if werr := writeRelayDialFrame(stream, head); werr != nil {
		_ = stream.Close()
		h.logger.Error("写 dial 指令失败", "target", req.Target, "error", werr)
		http.Error(w, fmt.Sprintf("写 dial 指令失败: %v", werr), http.StatusBadGateway)
		return nil, false
	}
	return stream, true
}

// dialResultTimeoutOrDefault 返回生效的拨号结果时限（零值 ⇒ 内置默认）。
func (h *RelayStreamHandler) dialResultTimeoutOrDefault() time.Duration {
	if h.dialResultTimeout > 0 {
		return h.dialResultTimeout
	}
	return relayStreamDialResultTimeout
}

// awaitRelayDialResult 带超时读叶子拨号结果帧（I27），返回是否继续（true=数据面就绪）。
// 叶子以 DialResultFrames 模式（relay start）运行时回帧；旧叶子/webrtc 直连不回帧 →
// 超时后 504。读帧 goroutine 在超时/取消路径经 stream.Abort() 回收（mux.Stream 无
// deadline，Abort 关闭 dataCh/done 立即解除 Read 阻塞）。
func (h *RelayStreamHandler) awaitRelayDialResult(w http.ResponseWriter, r *http.Request, stream mux.Stream, req RelayStreamRequest) bool {
	dialResultCh := make(chan hub.DialResultFrame, 1)
	readErrCh := make(chan error, 1)
	go func() {
		var result hub.DialResultFrame
		if rerr := readDialResultFrame(stream, &result); rerr != nil {
			readErrCh <- rerr
			return
		}
		dialResultCh <- result
	}()

	select {
	case result := <-dialResultCh:
		if result.DialResult != hub.DialResultOK {
			_ = stream.Abort()
			h.logger.Warn("叶子拨号失败", "target", req.Target, "addr", req.Addr, "message", result.Message)
			http.Error(w, fmt.Sprintf("目标拨号失败: %s", result.Message), http.StatusBadGateway)
			return false
		}
	case rerr := <-readErrCh:
		_ = stream.Abort()
		h.logger.Warn("读叶子拨号结果失败", "target", req.Target, "error", rerr)
		http.Error(w, fmt.Sprintf("读取拨号结果失败: %v", rerr), http.StatusBadGateway)
		return false
	case <-time.After(h.dialResultTimeoutOrDefault()):
		_ = stream.Abort()
		h.logger.Warn("等待叶子拨号结果超时", "target", req.Target, "addr", req.Addr)
		http.Error(w, "等待叶子拨号结果超时", http.StatusGatewayTimeout)
		return false
	case <-r.Context().Done():
		_ = stream.Abort()
		h.logger.Warn("中继请求已取消", "target", req.Target)
		return false
	}
	return true
}

// upgradeAndPump 把请求连接升级为原始 TCP 流并与中继流做双向泵送。
func (h *RelayStreamHandler) upgradeAndPump(w http.ResponseWriter, r *http.Request, stream relayStreamIface) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "服务器不支持连接升级", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, fmt.Sprintf("升级连接失败: %v", err), http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	// Hijack 后 http.ResponseWriter 不再可用；写首行表示连接建立
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 Connection Established\r\n\r\n")
	if err := rw.Flush(); err != nil {
		return
	}
	// 双向泵送：客户端连接 <-> 中继流（本地 mux 流，或跨 hub 上游连接）
	h.pumpRelayConn(rw, conn, stream, h.idleTimeout)
}

// serveForwarded 处理跨 hub 联邦转发：目标节点在本 hub 路由表未命中时，定位
// 上报该节点的联邦对端并转发（A→hub1→hub2→B 链式中继）。未配置转发器 / 目标
// 非联邦候选时返回 404（与旧行为一致）；防环命中返回 508；上游失败按状态映射。
//
// 安全边界：mesh 由调用方 AK 派生（meshFromRequest），PeerForNode 按 mesh 严格
// 匹配——跨 hub 转发不绕过 mesh 隔离。转发请求由对端 hub 的 /api/relay/stream
// 走 SproxySig 认证，目标节点仍须过目标侧拨号策略（SSRF 边界不因跨 hub 放宽）。
func (h *RelayStreamHandler) serveForwarded(w http.ResponseWriter, r *http.Request, req RelayStreamRequest) {
	if h.forwarder == nil {
		h.logger.Warn("流中继目标节点未找到", "target", req.Target)
		http.Error(w, fmt.Sprintf("目标节点 %s 未找到", req.Target), http.StatusNotFound)
		return
	}
	mesh := meshFromRequest(r)
	peers := h.forwarder.PeersForNode(hub.NodeID(req.Target), mesh)
	if len(peers) == 0 {
		h.logger.Warn("流中继目标节点非本地且非联邦候选", "target", req.Target, "mesh", mesh)
		http.Error(w, fmt.Sprintf("目标节点 %s 未找到", req.Target), http.StatusNotFound)
		return
	}
	hop := relayHopFrom(r)
	path, pathOK := relayPathFrom(r)
	if !pathOK {
		h.logger.Warn("流中继转发路径头超限，拒绝", "target", req.Target)
		http.Error(w, "X-Relay-Path 头超限", http.StatusBadRequest)
		return
	}
	// 故障转移：对端按序尝试、全部失败按防环/最近状态上报。逻辑见 forwardWithFailover。
	upstream, firstLoopFSE, lastFSE, lastPeerID, lastErr := h.forwardWithFailover(r.Context(), peers, req, hop, path)
	if upstream == nil {
		if lastFSE != nil {
			h.logger.Warn("跨 hub 中继转发失败", "target", req.Target, "peer", lastPeerID, "status", lastFSE.Status, "message", lastFSE.Message)
			http.Error(w, lastFSE.Message, lastFSE.Status)
			return
		}
		if firstLoopFSE != nil {
			h.logger.Warn("跨 hub 中继转发全部回源（防环）", "target", req.Target, "status", firstLoopFSE.Status, "message", firstLoopFSE.Message)
			http.Error(w, firstLoopFSE.Message, firstLoopFSE.Status)
			return
		}
		h.logger.Error("跨 hub 中继转发内部错误", "target", req.Target, "peer", lastPeerID, "error", lastErr)
		http.Error(w, "跨 hub 中继转发失败", http.StatusBadGateway)
		return
	}
	defer upstream.Close()

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "服务器不支持连接升级", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, fmt.Sprintf("升级连接失败: %v", err), http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 Connection Established\r\n\r\n")
	if err := rw.Flush(); err != nil {
		return
	}
	// 双向泵送：客户端连接 <-> 跨 hub 上游连接（对端 hub 的已升级流）
	h.pumpRelayConn(rw, conn, netConnStream{Conn: upstream}, h.idleTimeout)
}

// forwardWithFailover 按序尝试向多对端转发（故障转移）：首个成功即返回连接；全部失败
// 时返回最先遇到的防环状态与最近一次状态/错误，供调用方按优先级上报。防环检查在每个
// 对端上独立执行（Forward 内部对每个 peer 校验 hop/path）——508 也继续尝试剩余对端：
// 请求经对端 X 来（路径含 X），X 命中防环 508 不代表其它上报同节点的对端 Y 也会回源；
// 每个 Forward 独立防环、尝试次数 ≤ peer 数、每次握手 30s 有界，不削弱防环。
func (h *RelayStreamHandler) forwardWithFailover(ctx context.Context, peers []hub.FederationPeer, req RelayStreamRequest, hop int, path []string) (upstream net.Conn, firstLoopFSE, lastFSE *federation.StatusError, lastPeerID string, lastErr error) {
	for _, peer := range peers {
		conn, ferr := h.forwarder.Forward(ctx, peer, req.Target, req.Addr, hop, path)
		if ferr == nil {
			return conn, firstLoopFSE, lastFSE, lastPeerID, lastErr
		}
		lastErr = ferr
		lastPeerID = peer.ID
		if fse, ok := errors.AsType[*federation.StatusError](ferr); ok {
			lastFSE = fse
			if fse.Status == http.StatusLoopDetected && firstLoopFSE == nil {
				firstLoopFSE = fse
			}
		}
		h.logger.Warn("跨 hub 中继转发候选失败，尝试下一对端", "target", req.Target, "peer", peer.ID, "error", ferr)
	}
	return nil, firstLoopFSE, lastFSE, lastPeerID, lastErr
}

// relayHopFrom 读取跨 hub 转发请求的跳数头 X-Relay-Hop。
// 缺省/非法值按 0 处理（fail-safe：非法值不会放大跳数——各 hub 基于收到的值
// 递增并在转发前检查上限，链条长度仍受 maxHops 约束）。
func relayHopFrom(r *http.Request) int {
	v := strings.TrimSpace(r.Header.Get(federation.RelayForwardHopHeader))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// relayPathFrom 读取跨 hub 转发请求的路径头 X-Relay-Path（逗号分隔的已途经 hub ID）。
// 返回 (path, ok)：ok=false 表示路径头超限（拒绝，防头部放大——恶意客户端可发
// MB 级路径头让本 hub 原样写回对端，触发对端 max_header_bytes 兜底）。
func relayPathFrom(r *http.Request) ([]string, bool) {
	v := strings.TrimSpace(r.Header.Get(federation.RelayForwardPathHeader))
	if v == "" {
		return nil, true
	}
	if len(v) > MaxRelayPathBytes {
		return nil, false
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out, true
}

// relayStreamIface 抽象中继泵送所需的流操作（本地 mux.Stream 与跨 hub 上游
// net.Conn 均可满足），使 pumpRelayConn 对本地/跨 hub 两种中继路径复用同一套
// 泵送/半关闭/空闲超时逻辑。
type relayStreamIface interface {
	io.ReadWriteCloser
	CloseWrite() error
	// Abort 立即放弃（非阻塞）。mux.Stream 为 Abort；net.Conn 退化 Close。
	Abort() error
}

// netConnStream 把 net.Conn 适配为 relayStreamIface（跨 hub 上游连接用）。
// CloseWrite 透传底层（TCPConn 等支持半关闭）；Abort 退化为 Close（非阻塞）。
type netConnStream struct {
	net.Conn
}

func (s netConnStream) CloseWrite() error {
	if cw, ok := s.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return s.Close()
}

func (s netConnStream) Abort() error { return s.Close() }

// pumpRelayConn 在已劫持的客户端连接与中继流（本地 mux 流 / 跨 hub 上游连接）
// 之间双向泵送。
//
// 读侧必须用 rw.Reader（包含 conn + 已缓冲字节），否则 Hijack 时客户端在请求体后
// 追加的数据若已被 bufio 预读，从 conn 直接读会跳过缓冲字节导致流错位（I4'）。
// 写侧用 conn（rw.Writer 内部就是 conn）。
//
// P1-9 空闲超时：任一方向有字节流动即刷新 lastActive；watchdog 在 idleTimeout
// 内无任何数据则强制关闭两端，防"拿到 200 后不发"的客户端无限期占用叶子 FD。
//
// 半关闭宽限期（P0-4，对齐 leaf.go pump 的 C1 范本）：任一方向完成后，给另一方向
// relayStreamGrace 时间完成半关闭收尾——让在途响应仍可被读回（write-then-read
// 流不截断）。超时视为对端非合作，强制关闭释放。收尾路径统一用非阻塞 Abort()
// （writeCh 打满时阻塞版 Close 会永久挂起，I28），conn.Close() 亦非阻塞。
//
// 拷贝语义：两个方向都用 iostream.CopyFull 而非 io.Copy——stream 可能是 mux 流
// （窗口受限短写），io.Copy 遇到短写会返回 io.ErrShortWrite 并提前结束，调用点
// 丢弃返回值即静默截断（并在随后把截断当正常半关闭传播出去）。详见 iostream.CopyFull。
func (h *RelayStreamHandler) pumpRelayConn(rw *bufio.ReadWriter, conn net.Conn, stream relayStreamIface, idleTimeout time.Duration) {
	var lastActive atomic.Int64
	lastActive.Store(time.Now().UnixNano())
	done := make(chan struct{}, 2)
	go pumpRelayRead(stream, rw, &lastActive, done)
	go pumpRelayWrite(conn, stream, &lastActive, done)

	// P1-9 watchdog：空闲超时强制关闭（Abort 非阻塞，解除两个 CopyFull 的阻塞，
	// 随后的 done 收尾让泵送函数正常返回）。idleTimeout<=0 时不启用。
	if idleTimeout > 0 {
		watchdogDone := startPumpWatchdog(conn, stream, &lastActive, idleTimeout)
		defer close(watchdogDone)
	}

	awaitPumpCompletion(conn, stream, done)
}

// pumpRelayRead 把客户端读方向（rw.Reader 含已缓冲字节）拷到中继流，随后半关闭流写侧。
func pumpRelayRead(stream relayStreamIface, rw *bufio.ReadWriter, lastActive *atomic.Int64, done chan struct{}) {
	_, _ = iostream.CopyFull(stream, &activityReader{r: rw, lastActive: lastActive})
	_ = stream.CloseWrite()
	done <- struct{}{}
}

// pumpRelayWrite 把中继流读方向拷到客户端连接，随后半关闭客户端写侧（TCP FIN）。
// conn 为 Hijack 后的原始连接（*net.TCPConn）支持 CloseWrite；其他类型退化 Close。
func pumpRelayWrite(conn net.Conn, stream relayStreamIface, lastActive *atomic.Int64, done chan struct{}) {
	_, _ = iostream.CopyFull(conn, &activityReader{r: stream, lastActive: lastActive})
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = conn.Close()
	}
	done <- struct{}{}
}

// startPumpWatchdog 启动空闲超时 watchdog，返回终止信号 channel（调用方在泵送结束后
// close 以结束 watchdog goroutine）。
func startPumpWatchdog(conn net.Conn, stream relayStreamIface, lastActive *atomic.Int64, idleTimeout time.Duration) chan struct{} {
	// 防极小 idleTimeout 下 idleTimeout/2==0 使 time.NewTicker panic（当前
	// 生产值恒为 15min，此处为防御性下限，不影响语义）。
	pollInterval := idleTimeout / 2
	if pollInterval <= 0 {
		pollInterval = time.Millisecond
	}
	watchdogDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-watchdogDone:
				return
			case now := <-ticker.C:
				if now.Sub(time.Unix(0, lastActive.Load())) > idleTimeout {
					_ = conn.Close()
					_ = stream.Abort()
					return
				}
			}
		}
	}()
	return watchdogDone
}

// awaitPumpCompletion 等待两个方向的拷贝完成。任一方向完成后给另一方 relayStreamGrace
// 做半关闭收尾；超时（非合作对端）强制关闭两端，解除 CopyFull 对 conn/stream 的阻塞。
func awaitPumpCompletion(conn net.Conn, stream relayStreamIface, done <-chan struct{}) {
	remaining := 2
	var timeoutCh <-chan time.Time
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for remaining > 0 {
		select {
		case <-done:
			remaining--
			if remaining == 1 {
				// 一个方向完成：武装宽限期等待另一半完成半关闭收尾。
				timer = time.NewTimer(relayStreamGrace)
				timeoutCh = timer.C
			}
		case <-timeoutCh:
			// 非合作对端：强制关闭两端，解除 CopyFull 对 conn/stream 的阻塞。
			_ = conn.Close()
			_ = stream.Abort()
			for remaining > 0 { // 关闭后 Read/Write 立即返回，等待 goroutine 退出
				<-done
				remaining--
			}
			return
		}
	}
}

// activityReader 包装 io.Reader，Read 读到数据时刷新 lastActive（P1-9 空闲超时判定）。
// 中继泵送两个方向的读源（客户端 rw 与叶子 stream）都经此包装，任一方向有字节
// 流动即视为连接活跃。
type activityReader struct {
	r          io.Reader
	lastActive *atomic.Int64
}

func (a *activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.lastActive.Store(time.Now().UnixNano())
	}
	return n, err
}

// MeshCtxKey 是本包读取 mesh 的 **ctx key 类型**（导出 ⇒ 装配层写入时用同一 key）。
//
// 为什么用固定类型而不是「包级 var + 注入」：后者是**包级可变状态**
// （装配期写、测试并发读 ⇒ data race，AGENTS.md 硬规则 7b 明令禁止）。
type MeshCtxKey struct{}

// WithMesh 把 mesh 写入 ctx（装配层的 authMiddleware 用同一 key 写入）。
func WithMesh(ctx context.Context, mesh string) context.Context {
	return context.WithValue(ctx, MeshCtxKey{}, mesh)
}

// MeshFrom 从 ctx 取 mesh（未设置 ⇒ 空串 = 默认 mesh）。
func MeshFrom(ctx context.Context) string {
	v, _ := ctx.Value(MeshCtxKey{}).(string)
	return v
}

func meshFromRequest(r *http.Request) string {
	return MeshFrom(r.Context())
}

// Close 关闭底层联邦转发器（nil 安全；装配根的生命周期收尾调用）。
//
// 为什么由本包提供：`forwarder` 是本包的私有字段，装配根不应直接触达
// （「领域数据领域自持」：谁持有谁负责关闭）。
func (h *RelayStreamHandler) Close() {
	if h == nil || h.forwarder == nil {
		return
	}
	h.forwarder.Close()
}
