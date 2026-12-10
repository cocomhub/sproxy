// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// client_request.go 是 SDK 的**统一请求发送与签名**：doRequest / sendUnsigned / doRequestPrepared
// （上下文与 trace 注入、隧道或直连选择）、SproxySig 签名装配（RequestSigner / configSigner /
// sigRoundTripper / prehashBody），以及 doJSON 的响应解包与 Success 检查。
//
// 拆分说明见 client.go 顶部。

package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/sproxysig"
	"github.com/cocomhub/sproxy/pkg/telemetry"
	"github.com/cocomhub/sproxy/pkg/tempclean"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

// 直连模式下拼接 serverURL + urlPath 构造完整 URL。
func (c *FileClient) doRequest(ctx context.Context, method, urlPath string, body io.Reader, headers http.Header) (*http.Response, error) {
	// SproxySig 请求签名认证（AccessKey/AccessKeySecret）：发送前预计算 body 哈希，
	// 构造 Authorization 头；Secret 只本端计算签名，永不上线。api_keys 场景用 Bearer。
	// 注入自定义 Signer 时（WithRequestSigner）由该 Signer 全权接管签名与 body 处理，
	// 不再走默认 ConfigSigner 的 prehashBody / Authorization 装配。
	//
	// sendNoAuth（WithSendNoAuth，M14 TOTP 显式无凭据链路）：强制短路全部签名路径
	// （含注入的自定义 Signer ），请求直达公开端点——防带过期配置凭据的签名头被
	// authMiddleware 401 拒绝，TOTP 注册/登录整体不可用。
	if c.sendNoAuthEnabled() {
		return c.sendUnsigned(ctx, method, urlPath, body, headers)
	}
	if c.requestSigner != nil {
		req, err := c.newRequest(ctx, method, urlPath, body, headers)
		if err != nil {
			return nil, err
		}
		if serr := c.requestSigner.Sign(ctx, req); serr != nil {
			return nil, fmt.Errorf("SproxySig 签名失败: %w", serr)
		}
		return c.doRequestPrepared(ctx, req)
	}
	_, sk, _ := c.credentialsSnapshot()
	if sk != "" {
		sigAuth, signedBody, cleanup, serr := c.signRequest(method, urlPath, body)
		if serr != nil {
			return nil, fmt.Errorf("SproxySig 签名失败: %w", serr)
		}
		if cleanup != nil {
			defer cleanup()
		}
		body = signedBody
		if headers == nil {
			headers = make(http.Header)
		}
		headers.Set("Authorization", sigAuth)
	}

	req, err := c.newRequest(ctx, method, urlPath, body, headers)
	if err != nil {
		return nil, err
	}
	return c.doRequestPrepared(ctx, req)
}

// noClientTimeoutKey 是 ctx 中的私有键：标记「本次请求不要客户端级超时」
// （2026-10-23：/upload/complete 大文件转存可达 8-10 分钟，300s 客户端超时会先断）。
type noClientTimeoutKey struct{}

// WithNoClientTimeout 让本次请求**跳过 http.Client.Timeout**（仍保留 ctx deadline 与
// 全部签名/认证/追踪装配）。仅用于已知慢操作（complete 转存）。
func WithNoClientTimeout(ctx context.Context) context.Context {
	return context.WithValue(ctx, noClientTimeoutKey{}, true)
}

// noClientTimeoutFrom 报告本次请求是否要跳过客户端级超时。
func noClientTimeoutFrom(ctx context.Context) bool {
	v, _ := ctx.Value(noClientTimeoutKey{}).(bool)
	return v
}

// newRequest 构造带请求头的 http.Request（doRequest / sendUnsigned 各签名分支共用）。
func (c *FileClient) newRequest(ctx context.Context, method, urlPath string, body io.Reader, headers http.Header) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, urlPath, body)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	return req, nil
}

// sendUnsigned 构造**不签名**的直连请求（M14 TOTP 显式无凭据链路用）：与 doRequest
// 的核心装配共享，但跳过 signRequest / 注入 Signer——请求不带 Authorization 头直达
// 服务端公开端点（register/nonce/login）。
func (c *FileClient) sendUnsigned(ctx context.Context, method, urlPath string, body io.Reader, headers http.Header) (*http.Response, error) {
	req, err := c.newRequest(ctx, method, urlPath, body, headers)
	if err != nil {
		return nil, err
	}
	return c.doRequestPrepared(ctx, req)
}

// doRequestPrepared 完成追踪 span 注入并选择传输路径（隧道 / xfer / 直连）。
func (c *FileClient) doRequestPrepared(ctx context.Context, req *http.Request) (*http.Response, error) {
	// 追踪：为本次请求建立 span，并把 traceparent 头注入到请求头中。
	// tracer 为 nil 时按「完全关闭」处理（WithTracer(nil) 装的是 telemetry.Nop()；
	// 结构体零值构造的 FileClient 也走这条）：不建 span、不打日志、不注入 traceparent。
	tracer := c.tracer
	if tracer == nil {
		tracer = telemetry.Nop()
	}
	ctx2, end := tracer.StartSpan(ctx, req.Method+" "+req.URL.Path)
	defer end()
	tracer.Inject(ctx2, httpHeaderCarrier{req.Header})
	// 请求上下文改用 ctx2：span 生命周期覆盖实际传输，且后续 Context 版日志自动带 trace_id/span_id。
	req = req.WithContext(ctx2)

	// 隧道模式：使用相对 URL，隧道客户端加密，优先于其它路径。
	if c.tunnelClient != nil {
		if c.initError != nil {
			return nil, c.initError
		}
		// 长时流式请求（下载等）标记跳过隧道 HTTPClient 的整请求 Timeout——
		// WithTunnel 把 c.httpClient.Timeout（默认 300s）传给了 tunnel.NewClient，
		// 对弱网大文件下载会中途掐断（decrypt stream: unexpected EOF）。
		if noClientTimeoutFrom(req.Context()) {
			req = req.WithContext(tunnel.WithNoTimeout(req.Context()))
		}
		resp, err := c.tunnelClient.Do(req)
		return closeBodyIfErr(resp, err)
	}

	// 传输初始化失败：allowTransportFallback 时告警后回退直连，否则失败拒绝（fail-closed）。
	if c.initError != nil {
		if !c.allowTransportFallback {
			return nil, fmt.Errorf("transport initialization failed: %w", c.initError)
		}
		c.logger.WarnContext(ctx2, "transport unavailable, falling back to direct mode", "init_error", c.initError)
	}

	// xfer 传输层（QUIC/WebSocket 等）：直连上层不走，单独处理。
	if c.xferName != "" {
		resp, err := c.doRequestViaXfer(req)
		return closeBodyIfErr(resp, err)
	}

	return c.doDirect(ctx2, req)
}

// doDirect 直连模式：补全 server URL → 注入多用户 Bearer → 用隔离连接池发请求，
// 失败且可重放时经回退代理重发（网络类错误；不带 body 才能安全重放）。
func (c *FileClient) doDirect(ctx context.Context, req *http.Request) (*http.Response, error) {
	fullURL := c.serverURL + req.URL.Path
	if req.URL.RawQuery != "" {
		fullURL += "?" + req.URL.RawQuery
	}
	var err error
	req.URL, err = url.Parse(fullURL)
	if err != nil {
		return nil, fmt.Errorf("解析 URL 失败: %w", err)
	}
	// 直连模式且配置了多用户 API 密钥（api_keys，非 SproxySig）时注入 Bearer 头
	if c.authToken != "" && c.accessKeySecret == "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
	// **慢操作跳过客户端级超时（2026-10-23）**：ctx 显式标记（WithNoClientTimeout）时
	// 用去掉 Timeout 的临时 client（复用同一 Transport 连接池），避免 /upload/complete
	// 大文件转存（8-10 分钟）被 300s 提前掐断。
	hc := c.httpClient
	if hc == nil {
		// 不落 http.DefaultClient：自建隔离连接池（硬规则——共享连接池被外部
		// CloseIdleConnections 会打断在途请求）。统一 netutil.IsolatedTransport
		// （Clone 基座保留默认调校 + TLSClientConfig nil）。
		// 恢复隔离语义（#1059 把 httpc 默认池改为进程共享后此处曾退化为共享池 ⇒
		// 与下方注释及硬规则 17 相悖；显式 Isolated 保证 per-instance 独立连接池）。
		hc = httpc.NewHTTPClient(httpc.Options{Isolated: true})
	}
	if noClientTimeoutFrom(ctx) && hc.Timeout != 0 {
		hc = httpc.NewHTTPClient(httpc.Options{Transport: hc.Transport})
	}
	resp, err := hc.Do(req)
	if err != nil && c.downloadProxy != "" && isReplayable(req) {
		// 下载直连失败（网络类错误，非 HTTP 状态码）→ 同一请求重发经回退代理。
		// 仅无 body 请求可安全重放（body 已消费无法重放）；隧道/xfer 分支在上方已
		// return，不会到达这里。代理仍失败时返回代理错误（fail-closed，不静默降级）。
		proxyResp, proxyErr := c.doRequestViaProxy(ctx, req, err)
		if proxyErr != nil {
			return closeBodyIfErr(proxyResp, proxyErr)
		}
		return proxyResp, nil
	}
	return closeBodyIfErr(resp, err)
}

// isReplayable 判断请求是否可安全重放（回退代理重发需要请求体仍可读）。
// 下载/stat/list 等路径均为无 body 请求（GET/HEAD）⇒ 可重放；
// 带 body 的一次性流（上传 multipart、JSON 请求体）不可重放，直接返回原错误。
func isReplayable(req *http.Request) bool {
	if req == nil {
		return false
	}
	return req.Body == nil || req.Body == http.NoBody
}

// doRequestViaProxy 用带 Proxy 的隔离 Transport 重发同一请求（克隆后换 Transport，
// 不重新签名——Authorization 头随克隆保留；SproxySig 签名基于 body hash + headers
// 已计算，重发相同签名即可）。
func (c *FileClient) doRequestViaProxy(ctx context.Context, req *http.Request, directErr error) (*http.Response, error) {
	proxyURL, perr := url.Parse(c.downloadProxy)
	if perr != nil {
		return nil, fmt.Errorf("下载代理地址无效 %q: %w（直连错误: %v）", c.downloadProxy, perr, directErr)
	}
	tr := netutil.IsolatedTransport()
	tr.Proxy = http.ProxyURL(proxyURL)
	timeout := time.Duration(0)
	if c.httpClient != nil {
		timeout = c.httpClient.Timeout
	}
	proxyClient := httpc.NewHTTPClient(httpc.Options{
		Transport:     tr,
		ClientTimeout: timeout,
	})
	// 克隆请求：Header/URL 深拷贝，保留签名与凭据头；仅替换 Transport 发送。
	proxyReq := req.Clone(ctx)
	c.logger.WarnContext(ctx, "直连下载失败，回退代理重发", "direct_error", directErr.Error(), "proxy", c.downloadProxy, "url", req.URL.String())
	resp, err := proxyClient.Do(proxyReq)
	if err != nil {
		return resp, fmt.Errorf("直连失败且代理下载失败（%s）: %w（直连错误: %v）", c.downloadProxy, err, directErr)
	}
	return resp, nil
}

// RequestSigner 是请求签名器 seam：宿主可注入自有凭据源/签名器（替换默认
// ConfigSigner）。Sign 在请求「发送前」调用，可改写请求头（含 Authorization）与
// 请求体（req.Body）；签名器新增的头部必须存在于最终请求中。
type RequestSigner interface {
	Sign(ctx context.Context, req *http.Request) error
}

// ErrSkeyIDRequired 是 v2「skey-id 必传」缺失的哨兵错误（configSigner.Sign 返回）。
// 供 sigRoundTripper.RoundTrip 以 errors.Is 精确判定并附加既有引导文案；注入自定义
// Signer 的自定义错误原样透传、不被该哨兵改写。
var ErrSkeyIDRequired = errors.New("access_key_id 未配置（v2 skey-id 必传）")

// configSigner 是默认签名器：用 FileClient 配置的 access_key/access_key_secret/
// access_key_id 构造 SproxySig v2 签名头（承接现状 signRequest/sigRoundTripper 行为，
// 含 WithAccessKey/WithAccessKeyID 等 option 注入的字段；accessKeySecret=="" 时不签名
// ——公开端点直达）。凭据从持有者 FileClient 实时读取（隧道客户端在 option 应用过程中
// 创建，access_key_id 可能随后由 WithAccessKeyID 写入，不能构造时快照）。
type configSigner struct {
	c *FileClient
}

// Sign 为请求构造 SproxySig 签名头（HEAD 无 body，其余直连路径预计算哈希；隧道外层
// /tunnel 标 UNSIGNED 且不触碰 body）。两路径共用同一签名语义（R4-M3）。
func (s *configSigner) Sign(ctx context.Context, req *http.Request) error {
	if req == nil || req.URL == nil {
		return fmt.Errorf("signRequest: 非法请求（nil req/url）")
	}
	c := s.c
	// 凭据快照（RenewAccessKey 热替换并发安全）。
	ak, sk, id := c.credentialsSnapshot()
	// v2 skey-id 强制必传：配置了 access_key 但缺 access_key_id 且非 renew 引导
	// （allowMissingEntryID）→ 报错（v2 协议要求；renew 引导例外见 RenewAccessKey）。
	if ak != "" && id == "" && !c.allowMissingEntryID {
		return fmt.Errorf("%w: 请先 `sclient trust renew` 或配置 access_key_id", ErrSkeyIDRequired)
	}
	now := time.Now()
	h := sproxysig.Header{
		Version:    sproxysig.Version,
		AK:         ak,
		EntryID:    id,
		TS:         now.UnixMilli(),
		Exp:        now.Add(sproxysig.DefaultExpiry).UnixMilli(),
		Nonce:      sproxysig.NewNonce(),
		BodySHA256: sproxysig.UnsignedBody,
	}
	// 直连路径预计算 body 哈希——与现状 signRequest 一致：nil body → EmptyBodyHash
	// （prehashBody 对 nil 直接返回，无需独立分支）；非 nil 时才替换 req.Body（避免用
	// io.NopCloser 包裹 nil）。隧道外层（/tunnel）保持 UNSIGNED 且不得读取/替换
	// req.Body——流式加密帧为一次性不可重放流，spool 替换会破坏上行加密/关闭时序；
	// 原 sigRoundTripper 从不触碰 body（R3-M5 逐条对齐）。
	if !strings.HasSuffix(req.URL.Path, "/tunnel") {
		signedBody, bodyHash, cleanup, err := prehashBody(req.Body)
		if err != nil {
			return err
		}
		if cleanup != nil {
			defer cleanup()
		}
		h.BodySHA256 = bodyHash
		if signedBody != nil {
			req.Body = io.NopCloser(signedBody)
		}
	}
	req.Header.Set("Authorization", sproxysig.SignAndFormat(sk, h, req.Method, req.URL.EscapedPath(), req.URL.RawQuery))
	return nil
}

// signRequest 为请求构造 SproxySig 签名头，并返回可重放（已预计算哈希）的 body。
// v2 canonical：header 携带 skey-id=<skeyID>（c.accessKeyID），服务端
// verifySproxySigFromRing 以 (ak, skeyID) 精确取条目。skeyID 参与 canonical 拼装。
// **强制必传**：accessKey 非空但 skeyID 为空时返回错误（v2 协议要求；renew 引导
// 例外见 RenewAccessKey——首次 renew 前本端恰好无 skeyID）。
func (c *FileClient) signRequest(method, urlPath string, body io.Reader) (string, io.Reader, func(), error) {
	// 凭据快照（RenewAccessKey 热替换并发安全）。
	ak, sk, id := c.credentialsSnapshot()
	if ak != "" && id == "" && !c.allowMissingEntryID {
		return "", nil, nil, fmt.Errorf("%w: 请先 `sclient trust renew` 或配置 access_key_id", ErrSkeyIDRequired)
	}
	pathPart, queryPart, _ := strings.Cut(urlPath, "?")
	signedBody, bodyHash, cleanup, err := prehashBody(body)
	if err != nil {
		return "", nil, nil, err
	}
	now := time.Now()
	h := sproxysig.Header{
		Version:    sproxysig.Version,
		AK:         ak,
		EntryID:    id,
		TS:         now.UnixMilli(),
		Exp:        now.Add(sproxysig.DefaultExpiry).UnixMilli(),
		Nonce:      sproxysig.NewNonce(),
		BodySHA256: bodyHash,
	}
	return sproxysig.SignAndFormat(sk, h, method, pathPart, queryPart), signedBody, cleanup, nil
}

// prehashBody 计算 body 的 SHA-256（发送前预计算，供签名）。
//   - nil body → EmptyBodyHash，原样返回；
//   - 可回绕 reader（bytes.Reader / *os.File 等）→ 哈希后回绕，返回原 reader；
//   - 一次性流（io.Pipe / multipart）→ 缓存到临时文件并流式哈希（有界内存），
//     返回临时文件 reader + cleanup（请求完成后删除）。
func prehashBody(body io.Reader) (io.Reader, string, func(), error) {
	if body == nil {
		return nil, sproxysig.EmptyBodyHash(), nil, nil
	}
	if s, ok := body.(io.Seeker); ok {
		h := sha256.New()
		if _, err := io.Copy(h, body); err != nil {
			return nil, "", nil, err
		}
		if _, err := s.Seek(0, io.SeekStart); err != nil {
			return nil, "", nil, err
		}
		return body, hex.EncodeToString(h.Sum(nil)), nil, nil
	}
	// 收敛到固定父目录（不再散落在 Temp 根）：进程被强杀时残留可控、可按父目录批量清理。
	// 正常路径仍由 cleanup() 立即删除（调用方 defer）。
	dir := clientTempDir()
	if merr := os.MkdirAll(dir, 0o700); merr != nil {
		return nil, "", nil, merr
	}
	f, err := os.CreateTemp(dir, "sproxy-sig-body-*")
	if err != nil {
		return nil, "", nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), body); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, "", nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, "", nil, err
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}
	return f, hex.EncodeToString(h.Sum(nil)), cleanup, nil
}

// httpHeaderCarrier 适配 http.Header 为 telemetry.Carrier（http.Header 本身
// 不实现 Carrier 接口所需的 Get/Set 签名）。
type httpHeaderCarrier struct{ h http.Header }

func (c httpHeaderCarrier) Get(k string) string { return c.h.Get(k) }
func (c httpHeaderCarrier) Set(k, v string)     { c.h.Set(k, v) }

// sigRequestSigner 返回持有者 FileClient 生效的签名器：注入自定义 Signer 时用之，
// 否则默认 ConfigSigner。逐请求实时解析（同 accessKey/accessKeyID 实时读取——隧道
// 客户端在 option 应用过程中创建，signer 可能随后注入）。
func (c *FileClient) sigRequestSigner() RequestSigner {
	if c.requestSigner != nil {
		return c.requestSigner
	}
	return &configSigner{c: c}
}

// sigRoundTripper 是隧道外层客户端的 RoundTripper：给每个 /tunnel 请求
// 注入 SproxySig 签名（body_sha256=UNSIGNED，流式 body 无法整体哈希）。
// 服务端 authMiddleware 验签后派生隧道密钥解密；无签名则 401。
//
// 凭据从持有者 FileClient 实时读取（ak/sk/skeyID）：隧道客户端在 option 应用
// 过程中创建（WithTunnel），此时 access_key_id 可能尚未被 WithAccessKeyID 写入，
// 故不能构造时快照。令本载体引用 *FileClient 避免并发访问字段（签名字段构造后
// 不再被 writer 修改，读安全）。v2 协议强制必传 skey-id（缺则报错，见 RoundTrip）。
type sigRoundTripper struct {
	base http.RoundTripper
	c    *FileClient
}

func (rt *sigRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := rt.c.sigRequestSigner().Sign(context.Background(), req); err != nil {
		// v2 缺 skey-id：附加既有标准文案（错误文案与旧 sigRoundTripper 逐字一致）；
		// 其余错误（含注入 Signer 的自定义错误）原样透传，不回译/改写。
		if errors.Is(err, ErrSkeyIDRequired) {
			return nil, fmt.Errorf("%w: 请先 `sclient trust renew` 或配置 access_key_id", ErrSkeyIDRequired)
		}
		return nil, err
	}
	return rt.base.RoundTrip(req)
}

// closeBodyIfErr 在 (resp, err) 同时非 nil 的情况下关闭 resp.Body，避免连接 / 句柄泄漏。
// 这是 http.Client.Do 在某些错误（例如 redirect 策略错误）下会返回的非典型形态：返回了响应但同时报错。
// 调用方拿到 err 时通常 return，不会自己 Close，所以这里兜底。
func closeBodyIfErr(resp *http.Response, err error) (*http.Response, error) {
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, err
}

// successChecker 接口，响应体实现此接口时 doJSON 自动检查 Success 字段。
type successChecker interface {
	isSuccess() bool
	message() string
}

// doJSONResp 是 doJSON 的通用响应包装器，用于自动检查 Success 字段。
type doJSONResp struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

func (r *doJSONResp) isSuccess() bool { return r.Success }

func (r *doJSONResp) message() string { return r.Message }

// UploadResult 实现 successChecker 接口，支持 doJSON 自动检查。
func (r *UploadResult) isSuccess() bool { return r.Success }
func (r *UploadResult) message() string { return r.Message }

// doJSON 发送 JSON 请求体并解析 JSON 响应。
// 如果 respBody 实现了 successChecker 接口，会自动检查 Success 字段，
// 当 Success 为 false 时返回错误（包含 Message 字段）。
// 自动设置 Content-Type: application/json，在非 2xx 时返回错误。
// RequestRaw 发送任意 HTTP 请求（SproxySig 签名/隧道自动处理），返回原始响应。
// 供工具层在 FileClient 既有操作之外复用其签名与传输管线（如 read_file 直读 /download
// 到内存、write_file 直传 multipart、delete 显式校验 checksum）。
func (c *FileClient) RequestRaw(ctx context.Context, method, urlPath string, body io.Reader, headers http.Header) (*http.Response, error) {
	return c.doRequest(ctx, method, urlPath, body, headers)
}

// DoJSON 是 doJSON 的导出版本（SDK 通用 JSON 请求：签名/隧道自动处理）。
// 供外部调用方（sclient 等）发起 JSON API 请求。
func (c *FileClient) DoJSON(ctx context.Context, method, urlPath string, reqBody, respBody any) error {
	return c.doJSON(ctx, method, urlPath, reqBody, respBody)
}

func (c *FileClient) doJSON(ctx context.Context, method, urlPath string, reqBody, respBody any) error {
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	return c.doJSONWithHeaders(ctx, method, urlPath, headers, reqBody, respBody)
}

// DoJSONWithHeaders 同 DoJSON，但允许调用方附加请求头（presign complete 的
// X-File-Meta-Extra / X-File-MTime 等）。
func (c *FileClient) DoJSONWithHeaders(ctx context.Context, method, urlPath string, headers http.Header, reqBody, respBody any) error {
	if headers == nil {
		headers = make(http.Header)
	}
	if headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "application/json")
	}
	return c.doJSONWithHeaders(ctx, method, urlPath, headers, reqBody, respBody)
}

func (c *FileClient) doJSONWithHeaders(ctx context.Context, method, urlPath string, headers http.Header, reqBody, respBody any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		data, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("序列化请求体失败: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	resp, err := c.doRequest(ctx, method, urlPath, bodyReader, headers)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return doJSONStatusError(resp)
	}

	if respBody != nil {
		return doJSONDecodeBody(resp.Body, respBody)
	}
	return nil
}

// doJSONStatusError 把非 2xx 状态码映射为带上下文/哨兵的错误
// （NotFound→ErrNotFound，HTTP 507→ErrStorageFull）。
func doJSONStatusError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	err := fmt.Errorf("请求失败 (HTTP %d): %s", resp.StatusCode, string(body))
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ErrNotFound, err.Error())
	}
	// 未认证（401）映射为 ErrUnauthorized 哨兵：仅此错误才应触发 SK 轮换
	// （签名失效 / 凭据过期），5xx / 网络错误不触发（评审 P1-A：误轮换风暴）。
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w: %s", ErrUnauthorized, err.Error())
	}
	// 存储不足（HTTP 507）映射为 ErrStorageFull 哨兵错误，供调用方 errors.Is 精确判断
	// （链式操作的存储满退避重试依赖此判断，不再退化为脆弱的字符串匹配）
	if resp.StatusCode == http.StatusNotImplemented {
		return fmt.Errorf("%w: %s", ErrUnsupported, err.Error())
	}
	if resp.StatusCode == http.StatusInsufficientStorage {
		return fmt.Errorf("%w: %s", ErrStorageFull, err.Error())
	}
	return err
}

// doJSONDecodeBody 解析 JSON 响应体并自动检查 Success 字段（超出 10MB 上限拒收）。
func doJSONDecodeBody(r io.Reader, respBody any) error {
	limited := io.LimitReader(r, 10<<20) // 10MB 上限
	// **空体 / JSON null 必须视为错误**（修复 2026-11-11）：
	//
	// `json.Decoder.Decode` 对字面量 `null` **返回 nil error**，且对 struct 目标
	// 是 **no-op**（`respBody` 保持零值）。于是"服务端返回 200 + `null`"会伪装成
	// **成功但字段全空** —— 调用方只能拿到零值，症状漂移到最下游且极难定位
	// （实测：sdserver 的 `/api/resolve` 全量返回 null ⇒ 上游报"分享内无合格视频"，
	// 真实原因被掩盖 1619 次 / 成功仅 31 次）。
	data, err := io.ReadAll(limited)
	if err != nil {
		return fmt.Errorf("读取响应失败: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("响应体为空（期望 JSON 对象）")
	}
	if string(bytes.TrimSpace(data)) == "null" {
		return fmt.Errorf("响应体为 JSON null（期望 JSON 对象；服务端可能返回了 nil 载荷）")
	}
	if err := json.Unmarshal(data, respBody); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	// 自动检查 Success 字段
	if checker, ok := respBody.(successChecker); ok && !checker.isSuccess() {
		return fmt.Errorf("请求失败: %s", checker.message())
	}
	return nil
}

// clientTempRoot 是客户端签名临时文件的固定父目录名（收敛散落残留）。
const clientTempRoot = "sproxy-client"

// staleClientTempMaxAge 是孤儿判定阈值：超过该时长**未更新**的临时文件视为强杀/中断残留。
//
// 判据基于 mtime，因此**正在写入的活跃临时文件不会被误删**（它的 mtime 总是新的）。
// 取 1h：既能及时回收长跑进程中断留下的巨型残留（实测单个可达 2GiB），
// 又留足"请求 body 预填 + 长请求发送"的时间余量。
const staleClientTempMaxAge = time.Hour

// clientTempCleanupInterval 是**孤儿清理的节流间隔**。
//
// 为什么需要（2026-11-10 实测缺陷：临时文件堆积 64GiB）：
// 此前用 `sync.Once` ⇒ **每个进程只在首次调用时清理一次**。而批量上传这类**长跑进程**
// （sdserver 可连续运行数小时）运行期间产生的孤儿（请求被中断、进程被强杀、连接重置）
// **永远清不到** ⇒ `%TEMP%/sproxy-client/sproxy-sig-body-*` 持续累积到几十 GiB。
// 改为按时间节流（而不是 Once）后，长跑进程也会周期性回收；由于判据是 mtime，
// 活跃文件不受影响。
const clientTempCleanupInterval = 10 * time.Minute

// clientTempDir 返回客户端临时目录，并**节流**地 best-effort 清理孤儿文件
// （进程被强杀时 defer cleanup 不会执行，残留会累积）。
func clientTempDir() string {
	dir := filepath.Join(os.TempDir(), clientTempRoot)
	maybeCleanupClientTemp()
	return dir
}

// maybeCleanupClientTemp 节流执行孤儿清理（每 clientTempCleanupInterval 一次）。
//
// 复用 pkg/tempclean 的**唯一清理实现**（同时覆盖 secretdata / multipart 残留），
// 不另造清理逻辑。
func maybeCleanupClientTemp() {
	clientTempCleanupMu.Lock()
	defer clientTempCleanupMu.Unlock()
	if time.Since(clientTempCleanupAt) < clientTempCleanupInterval {
		return
	}
	clientTempCleanupAt = time.Now()
	tempclean.CleanupStale(staleClientTempMaxAge)
}

var (
	clientTempCleanupMu sync.Mutex
	// clientTempCleanupAt 是上次清理时间（零值 ⇒ 首次调用立即清理）。
	clientTempCleanupAt time.Time
)
