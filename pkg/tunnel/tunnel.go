// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package tunnel 提供基于 AES-256-GCM 的加密隧道转发功能。
//
// 核心能力
//
//   - 密钥管理：生成随机密钥（GenerateKey）、解析十六进制密钥（ParseKey）
//   - 加解密：AES-256-GCM 加密（Encrypt）和解密（Decrypt），nonce 随机生成并前置
//   - 编解码：Base64 编码（EncodeBody）和解码（DecodeBody），用于传输二进制数据
//   - 服务端：NewLocalHandler 返回标准 http.Handler，可嵌入任意 HTTP 服务
//   - 本地路由：NewLocalHandler 支持将相对路径请求直接路由到本地 handler，无需外部 HTTP 调用
//   - 客户端：Client 结构体提供 Do 方法，发送加密请求并解密响应
//   - 密钥来源：隧道密钥由认证层按 AK→SK 派生后放入请求 ctx（SetTunnelKey），
//     无进程级静态密钥，不可热替换
//   - 多路复用隧道：NewTunnel 基于 mux 层创建持久双向隧道，支持流复用和双向 HTTP 请求交换
//
// 协议格式
//
// 所有请求/响应统一使用帧协议（application/x-tunnel-frame）：
//
//	[4B big-endian metaLen][encrypted metadata][stream chunks...]
//
// 其中 encrypted metadata = Encrypt(key, metaJSON, AADMeta)，stream chunks 由 EncryptStream(key, body, writer, AADStream) 生成，
// 格式为 [2B chunkLen][nonce|ciphertext|tag]，每块独立加密。
// body 为空时 stream chunks 部分为零字节。
//
// 安全特性
//
//   - 每次加密使用随机 nonce（12 字节），相同明文产生不同密文
//   - GCM 模式提供认证加密，可检测篡改
//   - 密钥为 32 字节（AES-256），需通过安全通道分发
//
// 使用示例
//
// 服务端嵌入（key 参数仅占位；真实密钥由认证层按 AK→SK 派生后放入请求 ctx）：
//
//	mux := http.NewServeMux()
//	mux.Handle("POST /tunnel", tunnel.NewLocalHandler(nil, nil, nil))
//	http.ListenAndServe(":8080", mux)
//
// 客户端调用（标准库风格）：
//
//	client, _ := tunnel.NewClient("0123456789abcdef...", "http://proxy:8080/tunnel", 30*time.Second)
//	req, _ := http.NewRequest("GET", "https://api.example.com/data", nil)
//	resp, _ := client.Do(req)
//	defer resp.Body.Close()
//	io.Copy(os.Stdout, resp.Body)
package tunnel

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"golang.org/x/crypto/hkdf"
)

const (
	frameContentType  = "application/x-tunnel-frame"
	headerContentType = httpx.HeaderContentType
	// MaxMetadataBytes 限制 metadata 帧的最大长度（1 MiB），防止远程攻击者通过伪造的 metaLen 触发 OOM。
	// 合法 metadata 通常仅几百字节到几 KiB，1 MiB 已留足上限。
	MaxMetadataBytes = 1 << 20
	// AADMeta 是 metadata 加密使用的 AAD（Additional Authenticated Data）上下文标签。
	// 将密文绑定到"隧道 metadata 帧"这一特定上下文，防止密文被重放到其他上下文（如 stream body）。
	AADMeta = "tunnel:meta:v1"
	// AADStream 是流式 body 加密使用的 AAD 上下文标签。
	// 将密文绑定到"隧道流式 body"这一特定上下文，防止密文被重放到其他上下文（如 metadata 帧）。
	AADStream = "tunnel:stream:v1"

	// TunnelProtoV2 是流帧绑定协议的版本号（v2）：方向子密钥 + 单调块序号入 AAD。
	//
	// 语义：
	//   - Request.V 是客户端体帧版本（1/缺省 = v1；2 = 绑定式）；
	//   - Response.V 是服务端支持的最大版本（能力广告，恒为 2）；
	//   - 响应体帧版本与**请求体版本**一致（服务端按客户端所请求的版本回应）。
	//
	// 兼容：旧服务端忽略未知的 "v" 字段 ⇒ 固定 v1；新客户端首请求走 v1，
	// 看到 Response.V=2 后对后续请求升级 v2（无需额外握手 / 额外 RTT）。
	TunnelProtoV2 = 2
)

// ErrMetadataTooLarge 表示 metadata 帧长度超过 MaxMetadataBytes。
var ErrMetadataTooLarge = fmt.Errorf("metadata frame too large (> %d bytes)", MaxMetadataBytes)

// ErrTunnelKeyMissing 表示请求 context 中未携带隧道密钥（authMiddleware 未派生或
// 未对 /tunnel 验签）。认证驱动的隧道模式下这是拒绝请求的哨兵错误。
var ErrTunnelKeyMissing = fmt.Errorf("tunnel key missing in request context")

// Request 表示一个加密隧道请求，包含要转发到目标服务器的 HTTP 请求信息。
type Request struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	IAT     int64             `json:"iat,omitempty"` // 签发时间（Unix 秒），用于重放保护
	JTI     string            `json:"jti,omitempty"` // 请求唯一 ID（hex 16 字节），用于重放保护
	// V 是请求体流帧版本（1/缺省 = v1；TunnelProtoV2 = 绑定式）。
	// 旧服务端忽略本字段 ⇒ 固定 v1（新客户端兼容回落）。
	V int `json:"v,omitempty"`
}

// Response 表示加密隧道响应，包含目标服务器返回的 HTTP 响应信息。
type Response struct {
	Proto         string      `json:"proto"`
	Status        int         `json:"status"`
	Headers       http.Header `json:"headers"`
	ContentLength int64       `json:"content_length"`
	// V 是服务端支持的最大流帧版本（能力广告，新服务端恒为 TunnelProtoV2）。
	// 旧客户端忽略本字段；新客户端据此对**后续请求**升级，当前响应体按请求的 V 解。
	V int `json:"v,omitempty"`
}

// ParseKey 将十六进制字符串解析为 32 字节的 AES-256 密钥。
//
// hexKey 必须是 64 个十六进制字符（编码 32 字节）。
// 返回的密钥可直接用于 Encrypt、Decrypt、NewClient。
func ParseKey(hexKey string) ([]byte, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, fmt.Errorf("invalid key: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("key must be 32 bytes (64 hex chars)")
	}
	return key, nil
}

// GenerateKey 使用 crypto/rand 生成一个随机的 AES-256 密钥，返回 64 字符的十六进制字符串。
//
// 仅供需要手动构造/自检密钥的调用方使用：服务端与客户端的隧道密钥均由认证层按 AK→SK
// 经 DeriveTunnelKey 派生，不再有 tunnel_key 配置项。
func GenerateKey() (string, error) {
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return "", fmt.Errorf("generate key: %w", err)
	}
	return hex.EncodeToString(key), nil
}

// AccessKeyMesh 从 SproxySig AccessKey 提取 mesh 段（AK 形如 ak[-<mesh>]-<32hex>，
// 随机段兼容 legacy 16hex）。薄委托 pkg/accesskey.ParseMesh —— AK 解析一律收归
// accesskey 包（用户硬约束），本包不再自行解析 AK 结构（原内嵌字符串解析实现已删除）。
func AccessKeyMesh(ak string) string { return accesskey.ParseMesh(ak) }

// DeriveTunnelKey 从 SproxySig AccessKeySecret（SK，64 hex）派生 32B AES-256 隧道密钥。
// salt 固定字符串提供域分离；info=mesh_id（每 mesh 独立）。两端必须用相同参数。
func DeriveTunnelKey(skHex, meshID string) ([]byte, error) {
	secret, err := hex.DecodeString(skHex)
	if err != nil {
		return nil, fmt.Errorf("derive: invalid sk: %w", err)
	}
	if len(secret) != 32 {
		return nil, fmt.Errorf("derive: sk must be 32 bytes (64 hex chars), got %d", len(secret))
	}
	r := hkdf.New(sha256.New, secret, []byte("sproxy-tunnel-key-v1"), []byte(meshID))
	out := make([]byte, 32)
	if _, err := io.ReadFull(r, out); err != nil {
		return nil, fmt.Errorf("derive: %w", err)
	}
	return out, nil
}

// blockCache 缓存 AES cipher.Block 实例，避免同一密钥重复做密钥扩展。
// cipher.Block 接口是 goroutine-safe 的，可安全并发使用。
var blockCache sync.Map

// getCipherBlock 从缓存中获取 cipher.Block，缓存未命中时创建并缓存。
func getCipherBlock(key []byte) (cipher.Block, error) {
	k := string(key)
	if v, ok := blockCache.Load(k); ok {
		// 显式两值断言：errcheck(check-type-assertions) 要求检查类型断言结果，
		// 同时避免缓存类型异常时 panic。缓存内恒为 cipher.Block，此处仅防御。
		block, ok := v.(cipher.Block)
		if !ok {
			return nil, fmt.Errorf("tunnel: cipher block cache 类型异常: %T", v)
		}
		return block, nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	blockCache.Store(k, block)
	return block, nil
}

// Encrypt 使用 AES-256-GCM 加密明文，并通过 aad 将密文绑定到特定上下文。
//
// 返回的密文格式为：nonce（12 字节） + ciphertext + auth_tag（16 字节）。
// 每次调用生成随机 nonce，相同明文产生不同密文。
// aad 是额外认证数据（Additional Authenticated Data），不需要保密，但任何修改都会导致解密失败。
// 用于防止密文混淆攻击：将密文绑定到特定上下文（如协议版本、流方向）。
func Encrypt(key, plaintext, aad []byte) ([]byte, error) {
	block, err := getCipherBlock(key)
	if err != nil {
		return nil, fmt.Errorf("create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	ciphertext := gcm.Seal(nonce, nonce, plaintext, aad)
	return ciphertext, nil
}

// Decrypt 使用 AES-256-GCM 解密由 Encrypt 生成的密文。
//
// 自动从密文中提取 nonce（前 12 字节），然后进行 GCM 解密和认证。
// 如果密文被篡改或密钥不匹配，返回错误。
// aad 必须与加密时使用的 aad 一致，否则解密失败。
func Decrypt(key, data, aad []byte) ([]byte, error) {
	block, err := getCipherBlock(key)
	if err != nil {
		return nil, fmt.Errorf("create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create gcm: %w", err)
	}
	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return nil, fmt.Errorf("ciphertext too short")
	}
	nonce, ciphertext := data[:nonceSize], data[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt: %w", err)
	}
	return plaintext, nil
}

// encodeMetadataFrame 将 metadata JSON 加密后生成帧头：[4B big-endian metaLen][encrypted metadata]。
// 使用 AADMeta 作为 AAD 上下文标签，将密文绑定到 metadata 帧上下文。
func encodeMetadataFrame(key, metadataJSON []byte) ([]byte, error) {
	encMeta, err := Encrypt(key, metadataJSON, []byte(AADMeta))
	if err != nil {
		return nil, fmt.Errorf("encrypt metadata: %w", err)
	}
	buf := make([]byte, 4+len(encMeta))
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(encMeta)))
	copy(buf[4:], encMeta)
	return buf, nil
}

// decodeMetadataFrame 从 r 中读取 [4B metaLen][encrypted metadata]，解密后返回 metadata JSON。
// 读取完成后 r 的当前位置指向 stream chunks 的起始处。
// 如果 metaLen 超过 MaxMetadataBytes，返回 ErrMetadataTooLarge，防止恶意输入触发 OOM。
// 使用 AADMeta 作为 AAD 上下文标签，确保密文是针对 metadata 帧加密的。
func decodeMetadataFrame(r io.Reader, key []byte) ([]byte, error) {
	encMeta, err := readEncMeta(r)
	if err != nil {
		return nil, err
	}
	return Decrypt(key, encMeta, []byte(AADMeta))
}

// readEncMeta 从 r 中读取 [4B metaLen][encrypted metadata] 原始密文（不解密）。
// 为 resolveKey 和 decodeMetadataFrame 提供共享的帧解析逻辑。
func readEncMeta(r io.Reader) ([]byte, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, fmt.Errorf("read metadata length: %w", err)
	}
	metaLen := binary.BigEndian.Uint32(lenBuf[:])
	if metaLen > MaxMetadataBytes {
		return nil, ErrMetadataTooLarge
	}
	encMeta := make([]byte, metaLen)
	if _, err := io.ReadFull(r, encMeta); err != nil {
		return nil, fmt.Errorf("read metadata: %w", err)
	}
	return encMeta, nil
}

func flattenHeaders(h http.Header) map[string]string {
	if h == nil {
		return nil
	}
	r := make(map[string]string, len(h))
	for k, v := range h {
		if len(v) > 0 {
			r[k] = v[0]
		}
	}
	return r
}

// isRelativePath 判断 urlStr 是否为相对路径（以 / 开头且不包含 ://）。
func isRelativePath(urlStr string) bool {
	return !strings.Contains(urlStr, "://") && strings.HasPrefix(urlStr, "/")
}

type noopCloseReader struct{ io.Reader }

func (noopCloseReader) Close() error { return nil }

// streamRecorder 是一个自定义 http.ResponseWriter，将 handler 的输出通过 Pipe 流式输出，
// 供 EncryptStream 消费。状态码和响应头在首次 Write/WriteHeader 时确定并通知给加密 goroutine。
//
// 所有对 header / statusCode 的访问都通过 mu 串行化：
// 标准 http.Handler 约定单个 goroutine 使用 ResponseWriter，但响应头组装 goroutine 与
// handler goroutine 之间通过 metaReady 跨边界共享 header，因此显式加锁更安全。
//
// **状态码确定性（评审 I4 修复）**：此前仅首次 Write 触发 metaReady，handler 先 Write
// body 再调用 WriteHeader(500) 时，加密 goroutine 已在 Write 时读到 200 并发出元数据，
// 与后续 500 形成竞态（对端收到非确定 200/500）。现按标准 ResponseWriter 语义：
//   - 首次 WriteHeader 或首次 Write 触发 metaReady（首发冻结 statusCode）；
//   - Write 后再 WriteHeader 被忽略（wroteHeader 门）——状态码在 metaReady 关闭前
//     已由同一 happens-before 链写入，goroutine 收到 metaReady 后读到的即最终值（无竞态）。
type streamRecorder struct {
	header     http.Header
	sentHeader http.Header // freeze 快照（metaReady 关闭时锁定，消费者读它——后续 handler
	// 违约继续改 header 不影响已发送快照，消除并发 race，评审 M2）
	statusCode  int
	wroteHeader bool
	mu          sync.Mutex
	bodyWriter  *io.PipeWriter
	once        sync.Once
	metaReady   chan struct{}
}

func newStreamRecorder(bodyWriter *io.PipeWriter) *streamRecorder {
	return &streamRecorder{
		header:     make(http.Header),
		statusCode: http.StatusOK,
		bodyWriter: bodyWriter,
		metaReady:  make(chan struct{}),
	}
}

// freeze 在 metaReady 关闭前锁定 header 快照（消费者 metaReady 后读 sentHeader 无锁安全）。
func (sr *streamRecorder) freeze() {
	sr.mu.Lock()
	if sr.sentHeader == nil {
		sr.sentHeader = sr.header.Clone()
	}
	sr.mu.Unlock()
}

func (sr *streamRecorder) Header() http.Header {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	return sr.header
}

func (sr *streamRecorder) WriteHeader(code int) {
	sr.mu.Lock()
	if !sr.wroteHeader {
		sr.statusCode = code
		sr.wroteHeader = true
	}
	sr.mu.Unlock()
	// 首次 WriteHeader 也触发元数据就绪（此前仅在 Write 时触发）。
	sr.once.Do(func() {
		sr.freeze()
		close(sr.metaReady)
	})
}

func (sr *streamRecorder) Write(data []byte) (int, error) {
	sr.mu.Lock()
	sr.wroteHeader = true // 写过 body 后，后续 WriteHeader 不覆盖（标准语义）
	sr.mu.Unlock()
	sr.once.Do(func() {
		sr.freeze()
		close(sr.metaReady)
	})
	return sr.bodyWriter.Write(data)
}

// Flush 实现 http.Flusher：本地 handler（SSE/长轮询/逐条推送）据此判断响应可增量下发。
// body 经**无缓冲** io.Pipe 交给加密 goroutine：Write 返回时数据已被读取，加密循环
// 逐次 Read 立即成块（见 StreamEncryptor.EncryptStream 的分块语义），因此这里无需
// 额外缓冲/等待；真正的背压仍由 pipe 与流控窗口提供（不会无限缓存）。
func (sr *streamRecorder) Flush() {}

// 编译期断言：SSE/流式 handler 通过 http.ResponseController 检测 Flusher。
var _ http.Flusher = (*streamRecorder)(nil)
