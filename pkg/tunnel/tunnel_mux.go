// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/iostream"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
)

// defaultHandshakeTimeout 是隧道握手的默认超时；可经 WithHandshakeTimeout 覆写。
const defaultHandshakeTimeout = 30 * time.Second

// Tunnel 在一条 mux 多路复用连接之上提供 HTTP 请求-响应交换。
type Tunnel struct {
	mux             *mux.Mux
	key             []byte
	crypto          *tunnelCrypto
	handshake       sync.Once
	sessionKey      []byte
	skMu            sync.Mutex
	replayProtector *ReplayProtector

	// identity 是本端长时身份（可选，P1 身份 pinning）。
	identity *Identity
	// peerFingerprints 是对端身份指纹 pinning 列表（非空时握手 fail-closed 校验）。
	peerFingerprints []string
	// handshakeErr 记录 dialer 侧握手失败（仅配置 pin 时置位，fail-closed）。
	handshakeErr error
	// peerFP 记录握手获得的对端身份指纹（签名校验过，可作授权输入——契约见 PeerFingerprint）。
	peerFP string
	// handshakeTimeout 是本次隧道握手的超时（WithHandshakeTimeout 覆写，默认 30s）。
	handshakeTimeout time.Duration

	// proto 是已学习的流帧版本（0/1 = v1，>= TunnelProtoV2 = v2）。
	// 首请求走 v1（与旧对端互通），看到 Response.V >= 2 后对后续请求升级。
	proto atomic.Int32

	// maxConcurrentStreams 是 Serve 同时处理的流上限（0 = defaultMaxConcurrentStreams）。
	// 每流 = 一个 goroutine + 窗口缓冲（最多 ~64 KiB），单连接无限开流会放大资源；
	// xfer listener 的 Hub.MaxConnections 只限连接数，不限单连接的流数。
	maxConcurrentStreams int
}

// defaultMaxConcurrentStreams 是 Serve 的默认并发流上限（与 Hub.MaxConnections 默认 256
// 同一量级）。正常文件 API 并发（CLI/SDK 批量）远低于该值；超出走**背压**（暂停 Accept），
// 不直接报错。
const defaultMaxConcurrentStreams = 256

// WithMaxConcurrentStreams 覆写 Serve 的同时处理流上限（<=0 忽略，保持默认）。
func WithMaxConcurrentStreams(n int) TunnelOption {
	return func(t *Tunnel) {
		if n > 0 {
			t.maxConcurrentStreams = n
		}
	}
}

// TunnelOption 配置 Tunnel 的可选参数。
type TunnelOption func(*Tunnel)

// WithIdentity 设置本端长时身份密钥对（用于在对端 pin 本端时提供公钥）。
func WithIdentity(id *Identity) TunnelOption {
	return func(t *Tunnel) {
		t.identity = id
	}
}

// WithPeerFingerprints 设置对端身份指纹 pinning 列表。
// 配置后握手时校验对端身份指纹，不匹配或对端未提供身份时拒绝（fail-closed）。
func WithPeerFingerprints(fps []string) TunnelOption {
	return func(t *Tunnel) {
		t.peerFingerprints = append([]string(nil), fps...)
	}
}

// WithHandshakeTimeout 覆写本次隧道握手的超时（<=0 时忽略，保持默认 30s）。
// dialer 侧作用于 ensureHandshake，listener 侧作用于 Serve 进入 accept 循环前的握手。
//
// 为什么需要它：Serve 的握手与 accept 循环**共用传入 ctx**，调用方无法单独缩短握手
// 阶段；远程只读 listener 需要一个远小于 30s 的握手窗口（对端一建立连接即握手，没有
// 需要久等的场景），否则每个停滞对端都要拖满 30s 才被拒、连接迟迟不释放。
func WithHandshakeTimeout(d time.Duration) TunnelOption {
	return func(t *Tunnel) {
		if d > 0 {
			t.handshakeTimeout = d
		}
	}
}

func NewTunnel(m *mux.Mux, key []byte, opts ...TunnelOption) *Tunnel {
	t := &Tunnel{
		mux:              m,
		key:              key,
		crypto:           newTunnelCrypto(),
		replayProtector:  NewReplayProtector(),
		handshakeTimeout: defaultHandshakeTimeout,
	}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

// PeerFingerprint 返回**本次握手已确立**的对端身份指纹（Ed25519 公钥指纹）。
//
// 契约（可作授权输入——Y 一期远程只读面据此判定对端是哪个 mesh 节点）：
//   - 该值由对端在握手阶段提供，并经 ed25519.Verify 对其身份公钥做签名校验
//     （ecdh.go 的 readPeerIdentity）。签名消息绑定本次握手的双方临时 ECDH 公钥
//     （identitySigMessage），即 proof of possession：宣称某指纹的一方必须持有
//     对应私钥，且签名不可跨会话重放——**他人无法冒用该指纹**。
//   - 本端配置了 WithPeerFingerprints 时，握手另外要求该指纹命中 pin 列表，否则
//     握手 fail-closed 失败（ErrPeerFingerprintMismatch/ErrPeerFingerprintRequired），
//     此时本方法返回空串。未配置 pin 时返回值仍不可伪造，但**未经本端信任锚比对**——
//     把它当授权依据的调用方必须自行比对可信列表（pkg/server 的 mesh_readers 即如此）。
//   - 仅对 keyed 隧道（NewTunnel 的 key 非 nil，握手已执行）有意义。
//
// **调用方必须先判空**：空字符串 = 未认证（未握手、握手失败、对端无身份、或旧对端无
// 身份扩展），**不得据此授权**；只有非空值才可作为授权输入使用。
//
// 并发安全（内部 skMu 保护）。写入点即两处握手完成处：dialer 侧 ensureHandshake
// （受 sync.Once 约束，一次）、listener 侧 Serve 进入 accept 循环前。
func (t *Tunnel) PeerFingerprint() string {
	t.skMu.Lock()
	defer t.skMu.Unlock()
	return t.peerFP
}

// HandshakeErr 返回握手失败的错误（fail-closed pinning 路径）。
// 未配置 pin、握手成功或未握手时返回 nil。供调用方在 Do 失败后判断握手是否
// 失败，从而决定是否需要关闭并重建 mux（避免复用残留 mux 发起第二次握手，
// 见 pkg/client.getTunnelMux）。
func (t *Tunnel) HandshakeErr() error {
	t.skMu.Lock()
	defer t.skMu.Unlock()
	return t.handshakeErr
}

// ensureHandshake 确保 ECDH 握手已完成。
// 在 dialer 侧：首次调用时发起握手（m.Open），返回握手完成。
// 在 listener 侧：握手由 Serve 在进入 accept 循环前完成。
// 注意：握手受 sync.Once 保护只执行一次，因此使用 context.Background()
// 而非请求级 context——握手是一次性操作，影响整个隧道生命周期，
// 不应被单个请求的生命周期取消。
func (t *Tunnel) ensureHandshake() {
	if t.key == nil {
		return
	}
	t.handshake.Do(func() {
		if t.mux.Role() != mux.RoleDialer {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), t.handshakeTimeout)
		defer cancel()
		// C-1 修复：静态密钥参与会话密钥派生（非匿名 ECDH）。t.key 非 nil 才进入
		// 本分支，故此处恒传非 nil staticKey。与 listener 侧对称，确保两端派生一致。
		// 同步发布协议变更：旧对端（不混 key）与此端握手将因 sessionKey 不一致而失败。
		sk, peerFP, err := performHandshakeWithIdentity(ctx, t.mux, true, t.identity, t.peerFingerprints, t.key)
		switch {
		case err == nil:
			t.skMu.Lock()
			t.sessionKey = sk
			t.peerFP = peerFP
			t.skMu.Unlock()
		case len(t.peerFingerprints) > 0:
			// fail-closed：配置了 pin 但握手失败，隧道操作必须拒绝，不回退静态密钥。
			// handshakeErr 在 skMu 下写入，供 HandshakeErr() 并发安全读取。
			t.skMu.Lock()
			t.handshakeErr = fmt.Errorf("tunnel: 对端指纹校验失败: %w", err)
			t.skMu.Unlock()
			slog.Error("隧道握手失败（dialer，已配置对端指纹 pinning）", "error", err)
		default:
			slog.Warn("ECDH 握手失败（dialer），回退到静态密钥", "error", err)
		}
	})
}

// encryptionKey 返回用于加密的密钥。
// 必须确保 handshake 已完成后调用。
func (t *Tunnel) encryptionKey() []byte {
	if t.key == nil {
		return nil
	}
	t.skMu.Lock()
	sk := t.sessionKey
	t.skMu.Unlock()
	if sk != nil {
		return sk
	}
	return t.key
}

// Do 发送 HTTP 请求并返回响应。
func (t *Tunnel) Do(req *http.Request) (*http.Response, error) {
	// 在打开请求流之前确保握手已完成
	t.ensureHandshake()
	// fail-closed：配置了对端指纹 pinning 且握手校验失败时，拒绝所有隧道操作。
	if err := t.HandshakeErr(); err != nil {
		return nil, err
	}

	ctx := req.Context()
	ver := t.wireProto()
	stream, err := t.mux.Open(ctx)
	if err != nil {
		return nil, fmt.Errorf("tunnel: open stream: %w", err)
	}

	encKey := t.encryptionKey()
	if encKey != nil {
		// 加密路径：meta 与 body 首块合并为一次写（少一个 mux 帧/唤醒）。
		if err = t.sendEncryptedRequest(stream, req, ver); err != nil {
			stream.Close()
			return nil, err
		}
	} else {
		if err = t.sendRequestMeta(stream, req, ver); err != nil {
			stream.Close()
			return nil, err
		}
		if err = t.sendRequestBody(stream, req, ver); err != nil {
			stream.Close()
			return nil, err
		}
	}

	if err = stream.CloseWrite(); err != nil {
		stream.Close()
		return nil, fmt.Errorf("tunnel: close write: %w", err)
	}

	respMeta, err := t.readResponseMeta(stream)
	if err != nil {
		stream.Close()
		return nil, err
	}
	// 服务端能力广告：V>=2 ⇒ 后续请求升级（当前响应体仍按本次请求的 ver 解）。
	t.learnProto(respMeta.V)

	return &http.Response{
		Status:        fmt.Sprintf("%d %s", respMeta.Status, http.StatusText(respMeta.Status)),
		StatusCode:    respMeta.Status,
		Proto:         respMeta.Proto,
		Header:        respMeta.Headers.Clone(),
		Body:          &streamBody{stream: stream, key: t.encryptionKey(), proto: ver, crypto: t.crypto},
		ContentLength: respMeta.ContentLength,
	}, nil
}

// wireProto 返回本次请求使用的体帧版本（已学习的版本）。
func (t *Tunnel) wireProto() int {
	if t.proto.Load() >= TunnelProtoV2 {
		return TunnelProtoV2
	}
	return 1
}

// learnProto 按对端能力广告更新后续请求的版本（幂等）。
func (t *Tunnel) learnProto(peerMax int) {
	if peerMax >= TunnelProtoV2 {
		t.proto.Store(TunnelProtoV2)
		return
	}
	t.proto.Store(0)
}

// writeMetaFrame 把 [4B big-endian len][meta] 合并为**一次** writeFull。
// mux.Stream.Write 每次调用生成一个数据帧（writeLoop 一次唤醒 + 一次 conn.Send）：
// 分开写 len 与 meta 会让每个请求/响应多一个帧、多一次调度与系统调用（真实 TCP 空
// 请求的固定延迟对此敏感）。meta 通常仅数百字节，合并的 copy 成本远低于一帧开销。
func writeMetaFrame(w io.Writer, metaBytes []byte) error {
	buf := make([]byte, 4+len(metaBytes))
	binary.BigEndian.PutUint32(buf[:4], uint32(len(metaBytes)))
	copy(buf[4:], metaBytes)
	return iostream.WriteFull(w, buf)
}

// buildRequestMeta 序列化（并按需加密）请求元数据。
func (t *Tunnel) buildRequestMeta(req *http.Request, ver int, encKey []byte) ([]byte, error) {
	reqMeta := &Request{
		Method:  req.Method,
		URL:     req.URL.RequestURI(),
		Headers: flattenHeaders(req.Header),
		V:       ver,
	}
	// 有密钥时填充重放保护字段
	if encKey != nil {
		reqMeta.IAT = time.Now().Unix()
		reqMeta.JTI = generateJTI()
	}
	reqMetaJSON, err := json.Marshal(reqMeta)
	if err != nil {
		return nil, fmt.Errorf("tunnel: marshal request: %w", err)
	}
	if encKey == nil {
		return reqMetaJSON, nil
	}
	metaBytes, err := t.crypto.encryptMeta(encKey, reqMetaJSON, []byte(AADMeta))
	if err != nil {
		return nil, fmt.Errorf("tunnel: encrypt: %w", err)
	}
	return metaBytes, nil
}

// sendRequestMeta 将请求元数据序列化、加密并写入流（明文/兼容入口）。
func (t *Tunnel) sendRequestMeta(stream mux.Stream, req *http.Request, ver int) error {
	metaBytes, err := t.buildRequestMeta(req, ver, t.encryptionKey())
	if err != nil {
		return err
	}
	// writeMetaFrame：len+meta 合并成一次写（少一个 mux 帧/唤醒）；内部 writeFull
	// 处理 mux.Stream 的窗口受限短写，不得忽略返回的 n。
	if err := writeMetaFrame(stream, metaBytes); err != nil {
		return fmt.Errorf("tunnel: write meta: %w", err)
	}
	return nil
}

// sendEncryptedRequest 写加密请求：meta 与 body 首块合并成一次写，其余 body 继续
// 流式加密（同一加密器，v2 序号连续）。CloseWrite 由 Do 统一收尾。
func (t *Tunnel) sendEncryptedRequest(stream mux.Stream, req *http.Request, ver int) error {
	encKey := t.encryptionKey()
	metaBytes, err := t.buildRequestMeta(req, ver, encKey)
	if err != nil {
		return err
	}
	if req.Body == nil {
		return iostream.WriteFull(stream, metaPrefix(metaBytes))
	}
	return t.writeMetaAndEncryptedBody(stream, metaBytes, req.Body, encKey, DirClientToServer, ver)
}

// sendRequestBody 将请求体写入流（帧版本按协商的 ver）。
func (t *Tunnel) sendRequestBody(stream mux.Stream, req *http.Request, ver int) error {
	if req.Body == nil {
		return nil
	}
	defer stream.CloseWrite()
	encKey := t.encryptionKey()
	if encKey != nil {
		if _, err := t.crypto.encryptStream(encKey, req.Body, stream, []byte(AADStream), DirClientToServer, ver); err != nil {
			return fmt.Errorf("tunnel: encrypt body: %w", err)
		}
	} else {
		// iostream.CopyFull 而非 io.Copy：同 writeEncryptedResponse 的明文分支——mux
		// 流短写会让 io.Copy 提前返回 io.ErrShortWrite，明文模式下 >64 KB 的请求体
		// 因而必然写失败（此处返回值未丢弃，故是**响亮失败**而非静默截断，但同样是
		// 短写语义被误用）。
		if _, err := iostream.CopyFull(stream, req.Body); err != nil {
			return fmt.Errorf("tunnel: write body: %w", err)
		}
	}
	return nil
}

// readResponseMeta 从流中读取响应元数据。
func (t *Tunnel) readResponseMeta(stream mux.Stream) (*Response, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(stream, lenBuf[:]); err != nil {
		return nil, fmt.Errorf("tunnel: read resp meta len: %w", err)
	}
	metaLen := binary.BigEndian.Uint32(lenBuf[:])
	// 长度上限：与 readAndDecryptMeta / readEncMeta 保持一致。对端可伪造 4B 长度前缀，
	// 不校验会 make([]byte, metaLen)（最大 4 GiB）⇒ 远程 OOM。
	if metaLen > MaxMetadataBytes {
		return nil, ErrMetadataTooLarge
	}
	respMetaRaw := make([]byte, metaLen)
	if _, err := io.ReadFull(stream, respMetaRaw); err != nil {
		return nil, fmt.Errorf("tunnel: read resp meta: %w", err)
	}

	var respMeta Response
	encKey := t.encryptionKey()
	if encKey != nil {
		plainMeta, err := t.crypto.decryptMeta(encKey, respMetaRaw, []byte(AADMeta))
		if err != nil {
			return nil, fmt.Errorf("tunnel: decrypt resp: %w", err)
		}
		if err := json.Unmarshal(plainMeta, &respMeta); err != nil {
			return nil, fmt.Errorf("tunnel: unmarshal resp: %w", err)
		}
	} else {
		if err := json.Unmarshal(respMetaRaw, &respMeta); err != nil {
			return nil, fmt.Errorf("tunnel: unmarshal resp: %w", err)
		}
	}
	return &respMeta, nil
}

// Serve 在隧道上提供 HTTP 服务。
// 在进入 accept 循环前，同步执行 ECDH 握手（listener 侧）。
// keyed listener（t.key != nil）握手失败即返回错误终止（fail-closed）——C-1 修复后
// 会话密钥绑定静态密钥，握手失败意味着对端不知道 key（或版本不一致），任何回退都会
// 引入固定静态密钥加密（丧失前向保密 + 跨连接重放窄面），完整兑现 AD-3 红线
// 「绝不允许匿名 ECDH + 静态密钥仅作握手失败回退」。
// 未配置 key（明文模式）不握手，行为不变（向后兼容）。
//
// 契约：与 relay.Serve 一致——**ctx 取消（正常关闭，含握手中断）→ 返回 nil；
// 返回非 nil ⟺ 终止性错误**（握手超时/协议失败/身份校验失败、mux 被关闭且 ctx
// 仍存活）。调用方的 `if err != nil` 判空有意义（非恒真比较），应保留。
func (t *Tunnel) Serve(ctx context.Context, handler http.Handler) error {
	if t.key != nil && t.mux.Role() == mux.RoleListener {
		hctx, cancel := context.WithTimeout(ctx, t.handshakeTimeout)
		// C-1 修复：静态密钥参与会话密钥派生（非匿名 ECDH）。t.key 非 nil 才进入
		// 本分支，故此处恒传非 nil staticKey。与 dialer 侧对称，确保两端派生一致。
		// 同步发布协议变更：旧对端（不混 key）与此端握手将因 sessionKey 不一致而失败。
		sk, peerFP, err := performHandshakeWithIdentity(hctx, t.mux, false, t.identity, t.peerFingerprints, t.key)
		cancel()
		if err != nil {
			// 区分「停机导致的握手中断」与「真握手失败」：判据必须是**父 ctx**（而非
			// hctx）。父 ctx 取消时 m.Accept/读写随 ctx 一同返回，握手必然以中断告终，
			// 那是优雅停机，归一化为 nil（与下方 accept 循环同一契约），否则调用方会
			// 把正常关闭误报为 fail-closed 终止性错误。
			// 反之，hctx 还会因 handshakeTimeout 超时而结束——那是**真失败**（对端停滞
			// / 垃圾字节 / 版本不一致），此时父 ctx 仍存活，必须保持非 nil，绝不能被
			// 这里归零。协议失败与身份校验失败同样发生在父 ctx 存活期间，同理保持非 nil。
			if ctx.Err() != nil {
				return nil
			}
			// fail-closed（审查 Important #1）：keyed listener 握手失败不回退静态密钥——
			// 任何对端（含攻击者）若不知道 key，派生 sessionKey 与合法对端不同，握手
			// 虽在协议层成功但数据面首帧必然解密失败；此处握手显式失败（停滞/垃圾/版本
			// 不一致）同样拒绝。避免固定静态密钥回退丧失前向保密与引入跨连接重放面。
			return fmt.Errorf("tunnel: 握手失败（keyed listener，fail-closed）: %w", err)
		}
		t.skMu.Lock()
		t.sessionKey = sk
		t.peerFP = peerFP
		t.skMu.Unlock()
	}

	maxStreams := t.maxConcurrentStreams
	if maxStreams <= 0 {
		maxStreams = defaultMaxConcurrentStreams
	}
	return t.serveLoop(ctx, make(chan struct{}, maxStreams), handler)
}

// serveLoop 是 Serve 的 accept 循环（从 Serve 抽出以控制认知复杂度）：并发流上限
// 通过信号量实现——达到上限时暂停 Accept（mux acceptCh 继续缓冲，超出由 mux 拒绝），
// 是背压而非直接报错。
func (t *Tunnel) serveLoop(ctx context.Context, sem chan struct{}, handler http.Handler) error {
	for {
		stream, err := t.mux.Accept(ctx)
		if err != nil {
			if ctx.Err() != nil {
				// 正常关闭：Accept 因 ctx 取消而返回，不是错误（与 relay.Serve 同契约：
				// ctx 取消 → nil；返回非 nil ⟺ 终止性错误）。
				return nil
			}
			return fmt.Errorf("tunnel: accept: %w", err)
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			_ = stream.Close()
			return nil
		}
		// 流式响应路径（大文件内存优化）：本地 handler 输出经 Pipe 流式加密回传，
		// 避免整段缓冲。ctx 贯穿（停机取消中断流式 goroutine）。
		go func() {
			defer func() { <-sem }()
			t.handleStreamStreaming(ctx, stream, handler)
		}()
	}
}

// handleStreamStreaming 是流式响应路径（2026-10-05 集群出口大视频内存修复）：
// 本地 handler 输出经 io.Pipe 流式加密回传，避免整段缓冲（大文件/大 Range 持有侧
// 内存放大）。复用 dispatchLocal 的 streamRecorder 模式（handler_client.go:139）。
// ctx 贯穿（停机取消中断流式 goroutine）。
func (t *Tunnel) handleStreamStreaming(ctx context.Context, stream mux.Stream, handler http.Handler) {
	defer stream.CloseWrite()

	reqMeta, err := t.readAndDecryptMeta(stream)
	if err != nil {
		if t.key != nil {
			slog.Warn("隧道请求元数据解密失败（可能密钥不匹配/版本不一致）", "error", err)
		}
		// 请求体未被读取：关闭流给客户端发 FrameClose，解除其 Write 阻塞。
		_ = stream.Close()
		return
	}
	// 重放保护。
	if t.key != nil && (reqMeta.IAT > 0 || reqMeta.JTI != "") {
		if vErr := t.replayProtector.Validate(reqMeta.JTI, reqMeta.IAT); vErr != nil {
			errResp := bytes.NewBufferString(vErr.Error())
			t.writeEncryptedResponse(stream, http.StatusTooEarly, make(http.Header), errResp, t.requestProto(reqMeta))
			// 请求体未读：关闭流，解除客户端先写后读造成的互等。
			_ = stream.Close()
			return
		}
	}
	// 流帧版本协商：服务端支持到 TunnelProtoV2；请求版本过高 → 400（不静默降级）。
	if reqMeta.V > TunnelProtoV2 {
		errResp := bytes.NewBufferString("unsupported tunnel proto")
		t.writeEncryptedResponse(stream, http.StatusBadRequest, make(http.Header), errResp, 1)
		_ = stream.Close()
		return
	}
	proto := t.requestProto(reqMeta)
	var bodyReader io.ReadCloser
	encKey := t.encryptionKey()
	if encKey != nil {
		pr, pw := io.Pipe()
		bodyReader = pr
		go func() {
			_, decErr := t.crypto.decryptStream(encKey, stream, pw, []byte(AADStream), DirClientToServer, proto)
			pw.CloseWithError(decErr)
		}()
	} else {
		bodyReader = &noopCloseReader{Reader: stream}
	}
	// **ctx 贯穿（评审 I3 修复）**：用 NewRequestWithContext(ctx) 而非 http.NewRequest
	// （Background ctx）——本地 handler 因此感知隧道 ctx，连接/停机断开时 handler 被取消，
	// 与 dispatchLocal（handler_client.go:197）一致。
	localReq, err := http.NewRequestWithContext(ctx, reqMeta.Method, reqMeta.URL, bodyReader)
	if err != nil {
		// 请求体未被读取：关闭流解除客户端 Write 阻塞。
		_ = stream.Close()
		return
	}
	for k, v := range reqMeta.Headers {
		localReq.Header.Set(k, v)
	}

	// Pipe：本地 handler 写 body，流式加密 goroutine 读（镜像 dispatchLocal:139-199）。
	bodyPr, bodyPw := io.Pipe()
	sr := newStreamRecorder(bodyPw)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer bodyPr.Close()
		select {
		case <-sr.metaReady:
		case <-ctx.Done():
			return
		}
		sr.mu.Lock()
		code := sr.statusCode
		hdrs := sr.sentHeader.Clone()
		sr.mu.Unlock()
		t.writeEncryptedStream(stream, encKey, responseJSON(code, hdrs), bodyPr, proto)
	}()
	t.serveLocalStreaming(ctx, sr, handler, localReq, bodyPw, reqMeta.URL)
	// handler 可能未消费请求体（早拒绝/门禁/直接返回）：有界丢弃剩余 body。
	// 否则客户端仍在本方向写入，mux 流控窗口耗尽后永久阻塞在 Write——而客户端要先
	// 写完 body 才会读响应，双方互等（xfer 隧道没有 net/http 的 256 KiB drain 兜底）。
	drainUnreadRequestBody(stream, bodyReader)
	bodyReader.Close()
	<-done
}

// maxRequestBodyDrain 是 handler 早返回后最多丢弃的未消费请求体字节数（8 MiB）。
// 超过上限则关闭流（无界 drain 会被巨型 body 拖住；关闭流可让客户端 Write 立即失败）。
const maxRequestBodyDrain = 8 << 20

// drainUnreadRequestBody 有界读掉 handler 未消费的请求体（丢弃）。
func drainUnreadRequestBody(stream mux.Stream, r io.Reader) {
	if r == nil {
		return
	}
	n, err := io.CopyN(io.Discard, r, maxRequestBodyDrain)
	if err == nil && n == maxRequestBodyDrain {
		_ = stream.Close()
	}
}

// responseJSON 构造流式响应元数据（与 handler_client.go dispatchLocal 同构）。
func responseJSON(code int, hdrs http.Header) []byte {
	respMetaJSON, _ := json.Marshal(Response{
		Proto:         "HTTP/1.1",
		Status:        code,
		Headers:       hdrs,
		ContentLength: -1,
		V:             TunnelProtoV2,
	})
	return respMetaJSON
}

// serveLocalStreaming 同步运行本地 handler（流式路径；defer 兜底 panic/管道关闭）。
func (t *Tunnel) serveLocalStreaming(ctx context.Context, sr *streamRecorder, handler http.Handler, localReq *http.Request, bodyPw *io.PipeWriter, url string) {
	func() {
		defer func() {
			sr.once.Do(func() { close(sr.metaReady) })
			_ = bodyPw.Close()
			if rec := recover(); rec != nil {
				slog.Warn("隧道本地 handler panic（流式响应）", "panic", rec, "url", url)
			}
		}()
		handler.ServeHTTP(sr, localReq)
	}()
}

// writeEncryptedStream 写响应元数据帧 + 流式加密 body（handleStreamStreaming 用）。
func (t *Tunnel) writeEncryptedStream(stream mux.Stream, encKey []byte, respMetaJSON []byte, body io.Reader, proto int) {
	var metaBytes []byte
	if encKey != nil {
		metaBytes, _ = t.crypto.encryptMeta(encKey, respMetaJSON, []byte(AADMeta))
	} else {
		metaBytes = respMetaJSON
	}
	if encKey != nil {
		if err := t.writeMetaAndEncryptedBody(stream, metaBytes, body, encKey, DirServerToClient, proto); err != nil {
			return
		}
		return
	}
	if err := writeMetaFrame(stream, metaBytes); err != nil {
		return
	}
	_, _ = iostream.CopyFull(stream, body)
}

// requestProto 返回请求体帧版本（1/缺省 = v1；>= TunnelProtoV2 = v2）。
func (t *Tunnel) requestProto(req *Request) int {
	if req != nil && req.V >= TunnelProtoV2 {
		return TunnelProtoV2
	}
	return 1
}

// readAndDecryptMeta 从流中读取请求元数据。
func (t *Tunnel) readAndDecryptMeta(stream mux.Stream) (*Request, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(stream, lenBuf[:]); err != nil {
		return nil, err
	}
	metaLen := binary.BigEndian.Uint32(lenBuf[:])
	if metaLen > MaxMetadataBytes {
		return nil, ErrMetadataTooLarge
	}
	metaRaw := make([]byte, metaLen)
	if _, err := io.ReadFull(stream, metaRaw); err != nil {
		return nil, err
	}

	var reqMeta Request
	encKey := t.encryptionKey()
	if encKey != nil {
		plain, err := t.crypto.decryptMeta(encKey, metaRaw, []byte(AADMeta))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(plain, &reqMeta); err != nil {
			return nil, err
		}
	} else {
		if err := json.Unmarshal(metaRaw, &reqMeta); err != nil {
			return nil, err
		}
	}
	return &reqMeta, nil
}

// writeEncryptedResponse 将响应 metadata 和 body 写入流（proto 为响应体帧版本）。
func (t *Tunnel) writeEncryptedResponse(stream mux.Stream, code int, hdrs http.Header, buf *bytes.Buffer, proto int) {
	respMetaJSON, _ := json.Marshal(Response{
		Proto:         "HTTP/1.1",
		Status:        code,
		Headers:       hdrs,
		ContentLength: -1,
		V:             TunnelProtoV2,
	})

	encKey := t.encryptionKey()
	var metaBytes []byte
	if encKey != nil {
		metaBytes, _ = t.crypto.encryptMeta(encKey, respMetaJSON, []byte(AADMeta))
	} else {
		metaBytes = respMetaJSON
	}

	// writeMetaFrame：len+meta 合并成一次写（少一个 mux 帧/唤醒）。写失败（对端已关流）
	// 在此静默返回：本函数无错误返回位，且调用方 handleStream 的收尾路径对「对端已走」
	// 不做处理（与既有语义一致）。
	if err := writeMetaFrame(stream, metaBytes); err != nil {
		return
	}

	if encKey != nil {
		_, _ = t.crypto.encryptStream(encKey, buf, stream, []byte(AADStream), DirServerToClient, proto)
	} else {
		// iostream.CopyFull 而非 io.Copy：mux.Stream.Write 是窗口受限短写（见 CopyFull
		// 文档），io.Copy 会在首次短写处返回 io.ErrShortWrite 并提前结束——本调用点曾
		// 丢弃该返回值，于是**明文**隧道响应体在流控窗口处静默截断（实测 >64 KB 的
		// 70000/200000/1000000 B 响应全部只回传 65466 B = 65536 窗口 − 70 B 元数据，
		// 且 Do() 报成功）。返回的 error 与上方两处 writeFull 同语义：对端已关流导致
		// 写失败（非短写），按本函数既有约定静默收尾。
		_, _ = iostream.CopyFull(stream, buf)
	}
}

// streamBody 包装 mux.Stream 为 io.ReadCloser，用于响应体。
type streamBody struct {
	stream    mux.Stream
	key       []byte
	crypto    *tunnelCrypto
	proto     int       // 响应体帧版本（与本次请求的 Request.V 一致）
	initOnce  sync.Once // 仅用于 pipe 初始化
	closeOnce sync.Once // 仅用于关闭
	// pr 用原子指针：Close 可能与在途 Read 并发（HTTP 客户端取消/放弃响应体），
	// 普通字段的「initOnce 内写 / Close 读」会构成数据竞争。
	pr atomic.Pointer[io.PipeReader]

	// mu 保护 rdBuf：Read 使用预读缓冲，Close 归还缓冲到池。
	// 锁范围是「整个 Read」而非仅缓冲访问——Close 先关闭管道/流解除 Read 的阻塞，
	// 再拿锁归还缓冲，因此不会与阻塞中的 Read 死锁。
	mu     sync.Mutex
	closed atomic.Bool // Close 后 Read 直接返回 io.ErrClosedPipe（不再分配/读流）

	rdBuf []byte
	rdOff int
}

const streamBodyBufSize = 65536 // 64 KB 预读缓冲（池化复用）

// streamBodyBufPool 复用响应体预读缓冲：每个响应体原本要分配 64 KiB（即使 body 只有几百字节，
// 如 xfer 隧道上的 /api 列表类请求）。缓冲在 Read 持锁期间独占，Close 持锁归还，无并发共享。
var streamBodyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, streamBodyBufSize)
		return &b
	},
}

func (b *streamBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if b.key != nil {
		return b.readEncrypted(p)
	}
	return b.readPlain(p)
}

// ensureBuf 在 Read 持锁期间取得预读缓冲（池化复用；未命中时分配 64 KiB）。
func (b *streamBody) ensureBuf() {
	if b.rdBuf != nil {
		return
	}
	bp, _ := streamBodyBufPool.Get().(*[]byte)
	if bp == nil || cap(*bp) < streamBodyBufSize {
		b.rdBuf = make([]byte, streamBodyBufSize)
		return
	}
	b.rdBuf = (*bp)[:streamBodyBufSize]
}

// releaseBuf 在 Read/Close 互斥下归还预读缓冲（清零已用字节：内存卫生）。
func (b *streamBody) releaseBuf() {
	if b.rdBuf == nil {
		return
	}
	full := b.rdBuf[:cap(b.rdBuf)]
	clear(b.rdBuf)
	b.rdBuf = nil
	b.rdOff = 0
	streamBodyBufPool.Put(&full)
}

// readEncrypted 解密读路径：经 io.Pipe 从 DecryptStream 均匀取解密字节并按 64 KB 预读。
//
// 为什么保留后台解密 goroutine（而非在 Read 内同步 DecryptChunk）：实测同步化会把
// 1 MiB 响应体读取从 ~2.0 GB/s 降到 ~1.3–1.9 GB/s（解密与消费失去重叠，io.Pipe 同时
// 直接向预读缓冲交付）。goroutine 的正确收尾由 Close 保证：关闭管道 + 关闭流，两处
// 阻塞（pw.Write / stream.Read）都会立即解除，不再泄漏。
func (b *streamBody) readEncrypted(p []byte) (int, error) {
	if len(b.rdBuf) == 0 || b.rdOff >= len(b.rdBuf) {
		b.ensureBuf()
		b.initOnce.Do(func() {
			pr, pw := io.Pipe()
			b.pr.Store(pr)
			go func() {
				_, err := b.crypto.decryptStream(b.key, b.stream, pw, []byte(AADStream), DirServerToClient, b.proto)
				pw.CloseWithError(err)
			}()
		})
		pr := b.pr.Load()
		if pr == nil {
			return 0, io.ErrClosedPipe
		}
		buf := b.rdBuf[:cap(b.rdBuf)]
		n, err := pr.Read(buf)
		if err != nil && err != io.EOF {
			return 0, err
		}
		b.rdBuf = b.rdBuf[:n]
		b.rdOff = 0
		if n == 0 {
			return 0, io.EOF
		}
	}
	n := copy(p, b.rdBuf[b.rdOff:])
	b.rdOff += n
	return n, nil
}

// readPlain 明文读路径：直接从流上读取并按 64 KB 预读缓冲。
func (b *streamBody) readPlain(p []byte) (int, error) {
	if b.rdOff >= len(b.rdBuf) {
		b.ensureBuf()
		buf := b.rdBuf[:cap(b.rdBuf)]
		n, err := io.ReadAtLeast(b.stream, buf, 1)
		if err != nil && err != io.EOF {
			return 0, err
		}
		b.rdBuf = b.rdBuf[:n]
		b.rdOff = 0
		if n == 0 {
			return 0, io.EOF
		}
	}
	n := copy(p, b.rdBuf[b.rdOff:])
	b.rdOff += n
	return n, nil
}

// Close 释放响应体：关闭管道**并关闭底层流**。
//
// 旧实现加密路径只关 io.Pipe 就 return，不关 stream：若对端仍在写、客户端放弃响应体，
// 解密 goroutine 会阻塞在 stream.Read 上直到 mux 关闭（流/goroutine 泄漏）。关闭流后
// goroutine 的 Read 立即返回错误并退出（pr.Close 同时解除其在 pw.Write 上的阻塞）。
func (b *streamBody) Close() error {
	b.closeOnce.Do(func() {
		b.closed.Store(true)
		if pr := b.pr.Load(); pr != nil {
			_ = pr.Close()
		}
		_ = b.stream.Close()
		// 先关管道/流（解除在途 Read 的阻塞），再拿锁归还缓冲——顺序反了会与阻塞的
		// Read 死锁。
		b.mu.Lock()
		b.releaseBuf()
		b.mu.Unlock()
	})
	return nil
}
