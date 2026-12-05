// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/netutil"
)

// Handler 处理加密隧道请求，支持外部转发和本地路由两种模式。
//
// 外部转发（默认）：将加密请求解密后转发到外部目标 URL。
// 本地路由：当配置了 localHandler 且请求 URL 为相对路径时，将请求直接路由到本地 handler。
//
// 两种模式统一使用流式帧协议，响应体通过 Pipe 流式加密，不缓冲在内存中。
//
// 认证驱动：隧道编解码密钥不再由进程级静态 tunnel_key 提供，改由 authMiddleware
// 验签后按 AK→SK 派生密钥（SetTunnelKey 放入请求 ctx），ServeHTTP 用 GetTunnelKey(ctx)
// 解密 metadata 与 body、加密响应。未携带密钥的请求 401。
// 重放保护：ServeHTTP 中解析 metadata 后调用 replayProtector.Validate 检测重放攻击。
type Handler struct {
	httpClient      *http.Client
	localHandler    http.Handler
	logger          *slog.Logger
	replayProtector *ReplayProtector
	crypto          *tunnelCrypto
}

// HandlerOption 配置隧道 Handler 的可选行为（变参保证既有调用零改动）。
type HandlerOption func(*handlerOptions)

// handlerOptions 是 Handler 构造期的可注入依赖（实例级，不依赖包级全局）。
type handlerOptions struct {
	egressAllowCIDRs []string
	egressResolver   egressResolver
}

// WithEgressAllowCIDRs 为隧道外部转发显式放行 CIDR（如 127.0.0.1/32、192.168.0.0/16）。
//
// 默认（不配置）仅允许公网单播目标：回环/私网/链路本地/CGNAT 一律拒绝，防止任何持有
// 有效凭据的调用方把 sproxy 当作内网 SSRF 跳板。白名单只应用于外部转发（绝对 URL 分支），
// 不影响本地路由分支与 relay 出口策略（后者有自己的 --dial-allow）。
func WithEgressAllowCIDRs(cidrs []string) HandlerOption {
	return func(o *handlerOptions) {
		o.egressAllowCIDRs = append([]string(nil), cidrs...)
	}
}

// NewLocalHandler 创建加密隧道处理器：支持本地路由和外部转发两种模式。
//
// 当请求 URL 为相对路径（如 /upload，经 isRelativePath 判定）且在 local 中注册时，直接在当前
// 进程中转发到 local handler；否则走外部转发（绝对 URL 目标）。**本地路由传 nil 即为纯外部转发**
// ——本函数是唯一构造入口。
//
// 外部转发默认只允许公网单播目标（见 egress.go）；需要访问本机/内网调试服务时经
// WithEgressAllowCIDRs 显式放行。
//
// 密钥不在此构造（由 authMiddleware 派生后放入请求 ctx），key 参数仅占位（旧签名兼容）。
// logger 为 nil 时使用 slog.Default()。
func NewLocalHandler(key []byte, local http.Handler, logger *slog.Logger, opts ...HandlerOption) http.Handler {
	log := logger
	if log == nil {
		log = slog.Default()
	}
	var ho handlerOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&ho)
		}
	}
	allow, err := ParseEgressAllowCIDRs(ho.egressAllowCIDRs)
	if err != nil {
		// 配置校验已在启动期 fail-closed；此处兜底为「不放行」并告警（安全方向）。
		log.Warn("隧道外部转发白名单解析失败，回落仅公网策略", "error", err)
		allow = nil
	}
	return &Handler{
		httpClient:      newForwardHTTPClient(newEgressPolicy(allow, ho.egressResolver)),
		localHandler:    local,
		logger:          log,
		replayProtector: NewReplayProtector(),
		crypto:          newTunnelCrypto(),
	}
}

// newForwardHTTPClient 构造外部转发专用 client：连接建立时按 egress 策略校验目标 IP。
//
// 注意 Proxy 显式置 nil：环境 HTTP(S)_PROXY 会让 DialContext 只看到代理地址，从而
// 绕过目标 IP 校验；外部转发是安全边界，禁止环境代理隐式改道（需要代理的部署应在
// 上游显式配置并自行承担目标校验）。
func newForwardHTTPClient(policy *egressPolicy) *http.Client {
	tr := netutil.IsolatedTransport()
	tr.MaxIdleConns = 100
	tr.MaxIdleConnsPerHost = 10
	tr.IdleConnTimeout = 90 * time.Second
	tr.Proxy = nil
	tr.DialContext = policy.dialContext
	return httpc.NewHTTPClient(httpc.Options{Transport: tr})
}

// resolveKey 从请求体解析 metadata 帧并解密。
//
// 密钥从请求 context（GetTunnelKey）获取；未携带密钥返回 ErrTunnelKeyMissing。
// 返回：解密后的 metadata JSON、匹配的密钥（用于后续 body 流解密）、错误。
func (h *Handler) resolveKey(r io.Reader, key []byte) ([]byte, []byte, error) {
	encMeta, err := readEncMeta(r)
	if err != nil {
		return nil, nil, err
	}
	if len(key) == 0 {
		return nil, nil, ErrTunnelKeyMissing
	}
	data, err := h.crypto.decryptMeta(key, encMeta, []byte(AADMeta))
	if err != nil {
		return nil, nil, fmt.Errorf("decrypt metadata: %w", err)
	}
	return data, key, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 隧道密钥来自请求 context（authMiddleware 验签后派生）。
	key := GetTunnelKey(r.Context())
	if len(key) == 0 {
		h.logger.Warn("隧道请求缺少派生密钥", "remote_addr", r.RemoteAddr)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	h.logger.Debug("隧道请求", "method", r.Method, "remote_addr", r.RemoteAddr)

	// 1. 解析 metadata 帧，用 context 密钥解密
	metaJSON, resolvedKey, err := h.resolveKey(r.Body, key)
	if err != nil {
		h.logger.Error("解析隧道 metadata 失败", "error", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var req Request
	if err := json.Unmarshal(metaJSON, &req); err != nil {
		h.logger.Error("反序列化隧道请求失败", "error", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	// 流帧版本协商：服务端支持到 TunnelProtoV2；请求版本过高 → 400，不静默降级。
	if req.V > TunnelProtoV2 {
		h.logger.Warn("隧道请求版本不受支持", "v", req.V, "max", TunnelProtoV2)
		http.Error(w, "unsupported tunnel proto", http.StatusBadRequest)
		return
	}
	proto := 1
	if req.V >= TunnelProtoV2 {
		proto = TunnelProtoV2
	}

	h.logger.Debug("隧道请求 metadata", "method", req.Method, "url", req.URL, "proto", proto)

	// 3. 重放保护检查：如果 metadata 中包含 IAT/JTI，则验证
	if req.IAT > 0 || req.JTI != "" {
		if err := h.replayProtector.Validate(req.JTI, req.IAT); err != nil {
			_, _ = io.Copy(io.Discard, r.Body)
			r.Body.Close()
			h.logger.Warn("重放检测失败", "error", err, "jti", req.JTI)
			http.Error(w, "too early", http.StatusTooEarly) // 425
			return
		}
	}

	// 4. r.Body 剩余部分为流式加密 body，通过 Pipe + 流式解密（版本按协商）
	bodyPr, bodyPw := io.Pipe()
	go func() {
		_, decErr := h.crypto.decryptStream(resolvedKey, r.Body, bodyPw, []byte(AADStream), DirClientToServer, proto)
		bodyPw.CloseWithError(decErr)
	}()

	// 分支：本地路由 vs 外部转发
	if h.localHandler != nil && isRelativePath(req.URL) {
		h.dispatchLocal(w, r, &req, bodyPr, resolvedKey, proto)
	} else {
		h.forwardExternal(w, r, &req, bodyPr, resolvedKey, proto)
	}
}

// flushWriter 在每次写入后刷新外层 http.ResponseWriter。传统 `/tunnel` 的响应外层是
// net/http（bufio）：不 Flush 时 metaFrame 与 SSE 小块会一直缓冲到 handler 返回才发出。
// mux 路径直接写 mux.Stream，无此层缓冲，因此只需在此包装。
type flushWriter struct {
	w io.Writer
	f http.Flusher
}

func (fw flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if err == nil {
		fw.f.Flush()
	}
	return n, err
}

// flushAwareWriter 返回带逐写 Flush 的 writer（外层不支持 Flusher 时原样返回）。
func flushAwareWriter(w http.ResponseWriter) io.Writer {
	if fl, ok := w.(http.Flusher); ok {
		return flushWriter{w: w, f: fl}
	}
	return w
}

// dispatchLocal 将加密请求路由到本地 handler，响应体通过 Pipe 流式加密。
func (h *Handler) dispatchLocal(w http.ResponseWriter, r *http.Request, req *Request, body io.Reader, encKey []byte, proto int) {
	localReq, err := http.NewRequestWithContext(r.Context(), req.Method, req.URL, body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for k, v := range req.Headers {
		localReq.Header.Set(k, v)
	}

	// Pipe：本地 handler 写入 body，流式加密 goroutine 读取
	bodyPr, bodyPw := io.Pipe()
	sr := newStreamRecorder(bodyPw)

	// Goroutine：等待 metadata 就绪，写出 metadata 帧 + 流式加密 body
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer bodyPr.Close()

		select {
		case <-sr.metaReady:
		case <-r.Context().Done():
			return
		}

		sr.mu.Lock()
		code := sr.statusCode
		hdrs := sr.sentHeader.Clone()
		sr.mu.Unlock()

		respMetaJSON, _ := json.Marshal(Response{
			Proto:         "HTTP/1.1",
			Status:        code,
			Headers:       hdrs,
			ContentLength: -1,
			V:             TunnelProtoV2,
		})
		metaFrame, _ := h.crypto.encodeMetaFrame(encKey, respMetaJSON)

		out := flushAwareWriter(w)
		w.Header().Set(headerContentType, frameContentType)
		w.WriteHeader(http.StatusOK)
		_, _ = out.Write(metaFrame)
		_, _ = h.crypto.encryptStream(encKey, bodyPr, out, []byte(AADStream), DirServerToClient, proto)
	}()

	// 同步运行本地 handler。
	// 使用 defer + recover 兜底：handler 即便 panic，也能保证 metaReady 被关闭 + bodyPw 被 Close，
	// 避免上方 goroutine 永远阻塞在 <-sr.metaReady 而导致整个隧道 goroutine 泄漏。
	func() {
		defer func() {
			sr.once.Do(func() { close(sr.metaReady) })
			_ = bodyPw.Close()
			if rec := recover(); rec != nil {
				h.logger.Error("本地 handler panic", "panic", rec, "url", req.URL)
			}
		}()
		h.localHandler.ServeHTTP(sr, localReq)
	}()

	<-done
}

// forwardExternal 将加密请求转发到外部目标 URL（绝对 URL 分支）。
func (h *Handler) forwardExternal(w http.ResponseWriter, r *http.Request, req *Request, body io.Reader, encKey []byte, proto int) {
	// 只允许 http/https 绝对 URL：其它 scheme（file:// 等）不属于外部转发语义，
	// 且部分 scheme 由标准库按各自规则处理，提前拒绝避免进入非预期代码路径。
	target, perr := url.Parse(req.URL)
	if perr != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		h.logger.Warn("隧道外部转发目标非法", "url", req.URL, "error", perr)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	proxyReq, err := http.NewRequestWithContext(r.Context(), req.Method, req.URL, body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for k, v := range req.Headers {
		proxyReq.Header.Set(k, v)
	}

	resp, err := h.httpClient.Do(proxyReq)
	if err != nil {
		errMetaJSON, _ := json.Marshal(Response{Status: 502, Headers: make(http.Header), V: TunnelProtoV2})
		errMetaFrame, _ := h.crypto.encodeMetaFrame(encKey, errMetaJSON)
		out := flushAwareWriter(w)
		w.Header().Set(headerContentType, frameContentType)
		w.WriteHeader(http.StatusOK)
		_, _ = out.Write(errMetaFrame)
		if _, err = h.crypto.encryptStream(encKey, strings.NewReader(err.Error()), out, []byte(AADStream), DirServerToClient, proto); err != nil {
			h.logger.Error("隧道错误响应加密失败", "error", err)
		}
		return
	}
	defer resp.Body.Close()

	respMetaJSON, err := json.Marshal(Response{
		Proto:         resp.Proto,
		Status:        resp.StatusCode,
		Headers:       resp.Header.Clone(),
		ContentLength: resp.ContentLength,
		V:             TunnelProtoV2,
	})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	metaFrame, err := h.crypto.encodeMetaFrame(encKey, respMetaJSON)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	out := flushAwareWriter(w)
	w.Header().Set(headerContentType, frameContentType)
	w.WriteHeader(http.StatusOK)
	_, _ = out.Write(metaFrame)
	if _, err := h.crypto.encryptStream(encKey, resp.Body, out, []byte(AADStream), DirServerToClient, proto); err != nil {
		h.logger.Error("隧道响应加密失败", "error", err)
	}
}

// Client 是加密隧道客户端，用于向隧道服务端发送加密请求并接收解密响应。
//
// 零值不可用，必须通过 NewClient 创建。
type Client struct {
	Key        []byte
	TunnelURL  string
	HTTPClient *http.Client
	logger     *slog.Logger
	// proto 是已学习的流帧版本（0/1 = v1，>= TunnelProtoV2 = v2）。
	// 首请求走 v1（与旧服务端互通），看到 Response.V >= 2 后对后续请求升级。
	proto atomic.Int32

	crypto *tunnelCrypto
}

// NewClient 创建一个加密隧道客户端。
//
// 参数：
//   - hexKey: 64 位十六进制密钥字符串，与按 AK→SK 派生的隧道密钥一致
//   - tunnelURL: 隧道服务端地址，如 "http://proxy:8080/tunnel"
//   - timeout: HTTP 客户端超时时间
//   - logger: 日志记录器，为 nil 时使用 slog.Default()
//
// 如果 hexKey 格式无效（非 64 位十六进制），返回错误。
func NewClient(hexKey, tunnelURL string, timeout time.Duration, logger *slog.Logger) (*Client, error) {
	key, err := ParseKey(hexKey)
	if err != nil {
		return nil, err
	}
	log := logger
	if log == nil {
		log = slog.Default()
	}
	return &Client{
		Key:       key,
		TunnelURL: strings.TrimRight(tunnelURL, "/"),
		HTTPClient: httpc.NewHTTPClient(httpc.Options{
			ClientTimeout: timeout,
			// IsolatedTransport 基座（保留默认调校）+ 显式连接池调优覆写。
			Transport: func() *http.Transport {
				tr := netutil.IsolatedTransport()
				tr.MaxIdleConns = 100
				tr.MaxIdleConnsPerHost = 10
				tr.IdleConnTimeout = 90 * time.Second
				return tr
			}(),
		}),
		logger: log,
		crypto: newTunnelCrypto(),
	}, nil
}

// wireProto 返回本次请求使用的体帧版本（客户端已学习的版本）。
func (c *Client) wireProto() int {
	if c.proto.Load() >= TunnelProtoV2 {
		return TunnelProtoV2
	}
	return 1
}

// learnProto 按服务端能力广告更新后续请求的版本（幂等：>=2 升级，否则回落 v1）。
func (c *Client) learnProto(serverMax int) {
	if serverMax >= TunnelProtoV2 {
		c.proto.Store(TunnelProtoV2)
		return
	}
	c.proto.Store(0)
}

// noTimeoutKey 是 ctx 私有键：标记「本次隧道请求跳过 Client.HTTPClient.Timeout」。
type noTimeoutKey struct{}

// WithNoTimeout 标记 ctx 使 tunnel.Client.Do 跳过 http.Client.Timeout。
//
// 用途：隧道请求的 Timeout 是**整请求挂钟**上限（含流式响应体的读取），对下载这类
// 长时流式响应是错误的——弱网下大文件下载必然超过 300s ⇒ Client 提前掐断连接，
// 表现为解密中途 `decrypt stream: read chunk: unexpected EOF`。与 pkg/client 的
// WithNoClientTimeout 同语义（后者覆盖直连面，本标记覆盖隧道面）。
//
// 仍保留 ctx deadline/取消与 Transport 的连接级调校（TCP keepalive 等）。
func WithNoTimeout(ctx context.Context) context.Context {
	return context.WithValue(ctx, noTimeoutKey{}, true)
}

// noTimeoutFrom 报告本次隧道请求是否要跳过客户端级超时。
func noTimeoutFrom(ctx context.Context) bool {
	v, _ := ctx.Value(noTimeoutKey{}).(bool)
	return v
}

// tunnelHTTPClient 选择本次请求使用的 HTTP 客户端：标记了 WithNoTimeout 时
// 返回去掉 Timeout 的临时客户端（复用同一 Transport/连接池），否则返回原实例。
func (c *Client) tunnelHTTPClient(ctx context.Context) *http.Client {
	hc := c.HTTPClient
	if hc == nil {
		// 隔离连接池（#1059 后默认池为进程共享 ⇒ 必须显式 Isolated，避免本实例的
		// CloseIdleConnections/noTimeout 派生影响其它实例在途请求）。
		hc = httpc.NewHTTPClient(httpc.Options{Isolated: true})
	}
	if noTimeoutFrom(ctx) && hc.Timeout != 0 {
		return httpc.NewHTTPClient(httpc.Options{Transport: hc.Transport, CheckRedirect: hc.CheckRedirect, Jar: hc.Jar})
	}
	return hc
}

// Do 接受标准 *http.Request，通过加密隧道转发并返回标准 *http.Response。
//
// 使用标准库类型，调用方零学习成本。
// 所有请求/响应统一使用流式帧协议，内存占用恒定（不超过单个加密块大小）。
// 返回的 *http.Response.Body 为流式 Reader，调用方可边读边消费，关闭时自动释放底层连接。
// 目标返回非 2xx 状态码时，仍返回 *http.Response（非 error），StatusCode 正确反映目标状态。
//
// 流帧版本：首次请求用 v1（旧服务端可互通），服务端在响应 meta 广告 V>=2 后，
// 后续请求自动升级 v2（方向子密钥 + 单调序号；防重放/乱序/反射）。
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	ver := c.wireProto()
	headers := make(map[string]string)
	for k := range req.Header {
		headers[k] = req.Header.Get(k)
	}
	// 生成重放保护字段
	now := time.Now().Unix()
	jti := generateJTI()
	metaJSON, err := json.Marshal(&Request{
		Method:  req.Method,
		URL:     req.URL.String(),
		Headers: headers,
		IAT:     now,
		JTI:     jti,
		V:       ver,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal metadata: %w", err)
	}
	metaFrame, err := c.crypto.encodeMetaFrame(c.Key, metaJSON)
	if err != nil {
		return nil, fmt.Errorf("encode metadata frame: %w", err)
	}

	pr, pw := io.Pipe()
	go func() {
		var src io.Reader = strings.NewReader("")
		if req.Body != nil && req.Body != http.NoBody {
			defer req.Body.Close()
			src = req.Body
		}
		_, encErr := c.crypto.encryptStream(c.Key, src, pw, []byte(AADStream), DirClientToServer, ver)
		pw.CloseWithError(encErr)
	}()

	combined := io.MultiReader(bytes.NewReader(metaFrame), pr)
	tunnelReq, err := http.NewRequestWithContext(req.Context(), "POST", c.TunnelURL, combined)
	if err != nil {
		pr.Close()
		return nil, fmt.Errorf("create tunnel request: %w", err)
	}
	tunnelReq.Header.Set(headerContentType, frameContentType)
	// 全链路追踪：把内层请求的 traceparent 复制到外层 /tunnel 请求，
	// 使服务端外层 requestLogMiddleware 记录的外层请求 trace_id 与客户端 trace 关联。
	if tp := req.Header.Get("Traceparent"); tp != "" {
		tunnelReq.Header.Set("Traceparent", tp)
	}
	httpResp, err := c.tunnelHTTPClient(req.Context()).Do(tunnelReq)
	if err != nil {
		// 兜底关闭上行 pipe：请求体加密 goroutine 仍在阻塞写 pw（io.Copy 下游断流时
		// 永不返回），必须 Close 使 EncryptStream 的写立即失败, 否则 uploadWg.Wait() 死锁。
		pr.Close()
		return nil, fmt.Errorf("post request: %w", err)
	}

	if httpResp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(httpResp.Body)
		httpResp.Body.Close()
		// 非 200（如 400/425）：服务端可能未消费完请求体，同样兜底关闭上行 pipe,
		// 解除请求体加密 goroutine 的阻塞。
		pr.Close()
		return nil, fmt.Errorf("tunnel error (HTTP %d): %s", httpResp.StatusCode, string(errBody))
	}

	respMetaJSON, err := c.crypto.decodeMetaFrame(httpResp.Body, c.Key)
	if err != nil {
		httpResp.Body.Close()
		// 解码响应 metadata 失败同样意味着响应已结束, 上行 pipe 不再被消费,
		// 关闭避免请求体加密 goroutine 永久阻塞。
		pr.Close()
		return nil, fmt.Errorf("decode response metadata: %w", err)
	}
	var tunnelResp Response
	if err := json.Unmarshal(respMetaJSON, &tunnelResp); err != nil {
		httpResp.Body.Close()
		return nil, fmt.Errorf("unmarshal response metadata: %w", err)
	}
	// 服务端能力广告：V>=2 ⇒ 后续请求可升级（当前响应体仍按本次请求的 ver 解）。
	c.learnProto(tunnelResp.V)

	rpr, rpw := io.Pipe()
	go func() {
		_, decErr := c.crypto.decryptStream(c.Key, httpResp.Body, rpw, []byte(AADStream), DirServerToClient, ver)
		rpw.CloseWithError(decErr)
		httpResp.Body.Close()
	}()

	return &http.Response{
		Status:        fmt.Sprintf("%d %s", tunnelResp.Status, http.StatusText(tunnelResp.Status)),
		StatusCode:    tunnelResp.Status,
		Proto:         tunnelResp.Proto,
		Header:        tunnelResp.Headers.Clone(),
		Body:          &clientResponseBody{pr: rpr, outer: httpResp.Body},
		ContentLength: tunnelResp.ContentLength,
	}, nil
}

// clientResponseBody 是传统 /tunnel 客户端的响应体：Close 时同时关闭**外层 HTTP
// 响应体**。
//
// 必要性：解密 goroutine 可能阻塞在 httpResp.Body.Read（对端停发）；只关闭本地管道
// 不会解除该阻塞，goroutine 与连接会挂到外层请求超时（默认 300s）。关闭外层后
// transport 取消请求，Read 立即返回（与 mux 隧道 streamBody.Close 同一语义）。
type clientResponseBody struct {
	pr    *io.PipeReader
	outer io.Closer
}

func (b *clientResponseBody) Read(p []byte) (int, error) { return b.pr.Read(p) }

func (b *clientResponseBody) Close() error {
	err := b.pr.Close()
	if cerr := b.outer.Close(); err == nil {
		err = cerr
	}
	return err
}
