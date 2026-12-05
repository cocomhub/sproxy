// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

// DefaultChunkSize 是 EncryptStream 默认的块大小（64 KB）。
// 每个块使用随机 nonce 独立加密。可在调用 EncryptStream 前修改此变量以调整块大小。
var DefaultChunkSize = 64 * 1024

// maxChunkLen 是 DecryptStream 接受的单帧密文最大字节数，
// 等于 DefaultChunkSize 明文 + GCM nonce(12) + tag(16) + 一点冗余。
// 用于在解析帧长度后拒绝异常巨大的 chunk，避免 make([]byte, chunkLen) 触发 OOM。
// 若运行时修改了 DefaultChunkSize，应同步更新 maxChunkLen。
var maxChunkLen = DefaultChunkSize + 64

// chunkPool 减少 chunk 级别 []byte 缓冲区的分配次数。
// 缓冲区容量为 DefaultChunkSize+64，可同时满足加密明文缓冲和解密密文缓冲需求。
var chunkPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, DefaultChunkSize+64)
		return &b
	},
}

// getBuf 从 chunkPool 获取一个至少 size 字节的 []byte。
// 返回的切片 len 为 size，cap 至少为 size。
func getBuf(size int) []byte {
	bp := chunkPool.Get().(*[]byte) //nolint:errcheck
	if cap(*bp) >= size {
		return (*bp)[:size]
	}
	// 缓冲区太小，放回池中并分配新的
	chunkPool.Put(bp)
	return make([]byte, size)
}

// putBuf 将 buf 的前 used 个字节清零后归还到 chunkPool。
// used 应为 buf 中实际被使用的字节数。
func putBuf(buf []byte, used int) {
	for i := range used {
		buf[i] = 0
	}
	chunkPool.Put(&buf)
}

// EncryptStream 从 r 中分块读取数据，使用 AES-256-GCM 独立加密每个块，
// 并将帧格式的密文写入 w。
//
// 帧格式：每个块先写入 4 字节大端序的密文长度，再写入 [nonce(12字节) | ciphertext | tag(16字节)]。
// 每个块使用随机 nonce 独立加密，块大小为 DefaultChunkSize（64KB），
// 最后一个块可能小于该值。
//
// aad 是额外认证数据，将每个块密文绑定到特定上下文（如 AADStream）。
// 返回写入 w 的总字节数。当 r 返回 io.EOF 时正常结束。
//
// EncryptStream 等价于 EncryptStreamWithChunkSize(key, r, w, DefaultChunkSize, aad)。
func EncryptStream(key []byte, r io.Reader, w io.Writer, aad []byte) (int64, error) {
	return EncryptStreamWithChunkSize(key, r, w, DefaultChunkSize, aad)
}

// EncryptStreamWithChunkSize 与 EncryptStream 行为一致，但允许指定块大小 chunkSize。
//
// chunkSize 每块的明文大小。较大的块可降低帧头（4 字节长度 + nonce）开销，
// 但会增大单次分配和加密延迟。
func EncryptStreamWithChunkSize(key []byte, r io.Reader, w io.Writer, chunkSize int, aad []byte) (int64, error) {
	enc, err := NewStreamEncryptor(key, chunkSize)
	if err != nil {
		return 0, err
	}
	return enc.EncryptStream(r, w, aad)
}

// DecryptStream 从 r 中读取 EncryptStream 生成的帧格式密文，
// 使用 AES-256-GCM 解密每个块，并将明文写入 w。
//
// 读取格式：先读 4 字节大端序长度获取块密文长度，再读取对应字节数的密文块。
// 每个密文块格式为 [nonce(12字节) | ciphertext | tag(16字节)]，
// nonce 为块的前 12 字节，用于 GCM 解密。
//
// aad 必须与加密时使用的 aad 一致，否则解密失败。
// 返回写入 w 的总字节数。当 r 返回 io.EOF（无更多块）时正常结束。
// 如果任一块解密失败，返回错误。
//
// 前提：w **不得**是短写 Writer（同 DecryptChunk 的 M2 说明）——树内调用点恒为
// io.PipeWriter；短写 Writer 需调用方自行循环写足后再传入。
//
// DecryptStream 等价于 DecryptStreamWithChunkSize(key, r, w, maxChunkLen, aad)。
func DecryptStream(key []byte, r io.Reader, w io.Writer, aad []byte) (int64, error) {
	return DecryptStreamWithChunkSize(key, r, w, maxChunkLen, aad)
}

// DecryptStreamWithChunkSize 与 DecryptStream 行为一致，但允许指定最大块大小 maxChunkSize。
//
// maxChunkSize 为单帧密文最大允许字节数，超出时返回错误，防止恶意超大帧触发 OOM。
func DecryptStreamWithChunkSize(key []byte, r io.Reader, w io.Writer, maxChunkSize int, aad []byte) (int64, error) {
	dec, err := NewStreamDecryptor(key, maxChunkSize)
	if err != nil {
		return 0, err
	}
	return dec.DecryptStream(r, w, aad)
}

// Direction 是流帧方向（v2 绑定用）：方向参与子密钥派生与 AAD，防止同一密钥下
// 上下行密文互相反射。
type Direction byte

const (
	// DirClientToServer 是客户端 → 服务端方向（请求体）。
	DirClientToServer Direction = 1
	// DirServerToClient 是服务端 → 客户端方向（响应体）。
	DirServerToClient Direction = 2
)

// streamDirSalt / streamDirInfo 是方向子密钥派生的域分离标签（v2）。
var (
	streamDirSalt = []byte("sproxy-tunnel-dir-v2-salt")
	streamDirInfo = map[Direction]string{
		DirClientToServer: "sproxy-tunnel-dir-v2:c2s",
		DirServerToClient: "sproxy-tunnel-dir-v2:s2c",
	}
)

// deriveDirectionalKey 由基础密钥派生方向子密钥（HKDF-SHA256）。
// 两端对同一方向派生结果一致；方向不同则密钥不同（防反射）。
func deriveDirectionalKey(base []byte, dir Direction) ([]byte, error) {
	info, ok := streamDirInfo[dir]
	if !ok {
		return nil, fmt.Errorf("stream v2: 非法方向 %d", dir)
	}
	return hkdf.Key(sha256.New, base, streamDirSalt, info, 32)
}

// boundStreamAADInto 在基础 AAD 后追加方向 + 单调块序号（v2），写入 dst 并返回。
//
// 乱序/重放会使序号不匹配 → GCM 认证失败；方向不同 → AAD 也不同。
// 用调用方传入的缓冲（通常是栈上数组）避免每块一次堆分配——64 KiB/块的热路径。
func boundStreamAADInto(dst, base []byte, dir Direction, seq uint64) []byte {
	dst = append(dst[:0], base...)
	dst = append(dst, byte(dir))
	var s [8]byte
	binary.BigEndian.PutUint64(s[:], seq)
	return append(dst, s[:]...)
}

// putBufCipher 归还**只含密文/nonce**的池化缓冲（无需清零：不影响敏感数据，且下次使用会覆写）。
func putBufCipher(buf []byte) {
	chunkPool.Put(&buf)
}

// StreamEncryptor 封装 AES-256-GCM 流式加密。
type StreamEncryptor struct {
	gcm       cipher.AEAD
	chunkSize int
	lenBuf    []byte
	// v2 绑定：方向 + 已加密块序号；bound=false 时保持 v1 行为（零回归）。
	bound bool
	dir   Direction
	seq   uint64
}

// newStreamEncryptorAEAD 用已初始化的 AEAD 构造 v1 流加密器（避免重复 key schedule）。
func newStreamEncryptorAEAD(aead cipher.AEAD, chunkSize int) *StreamEncryptor {
	return &StreamEncryptor{gcm: aead, chunkSize: chunkSize, lenBuf: make([]byte, 4)}
}

// newBoundStreamEncryptorAEAD 用已派生的方向 AEAD 构造 v2 绑定流加密器；seq 从 0 开始。
func newBoundStreamEncryptorAEAD(aead cipher.AEAD, dir Direction, chunkSize int) *StreamEncryptor {
	e := newStreamEncryptorAEAD(aead, chunkSize)
	e.bound = true
	e.dir = dir
	return e
}

// NewStreamEncryptor 创建流加密器（v1 帧：每块随机 nonce + 固定 AAD，无块序号绑定）。
func NewStreamEncryptor(key []byte, chunkSize int) (*StreamEncryptor, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("encrypt stream: create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("encrypt stream: create gcm: %w", err)
	}
	return newStreamEncryptorAEAD(gcm, chunkSize), nil
}

// NewBoundStreamEncryptor 创建 v2 绑定流加密器：方向子密钥 + 单调块序号进 AAD。
//
// 安全语义：同一方向内重放/乱序密文块会使序号不匹配（GCM 认证失败）；
// 上下行用不同子密钥 + AAD，响应密文无法反射成请求密文。
func NewBoundStreamEncryptor(key []byte, chunkSize int, dir Direction) (*StreamEncryptor, error) {
	sub, err := deriveDirectionalKey(key, dir)
	if err != nil {
		return nil, err
	}
	e, err := NewStreamEncryptor(sub, chunkSize)
	if err != nil {
		return nil, err
	}
	e.bound = true
	e.dir = dir
	return e, nil
}

// writeFull 把 b 全部写入 w，循环处理短写。
//
// 必要性：mux.Stream.Write 是**窗口受限的短写**语义（剩余流控窗口小于 b 时只投递
// 窗口允许的一段，返回 n < len(b) 且 err == nil）。实现见 pkg/tunnel/mux/stream.go
// 的 (*stream).Write（等待窗口 >0 后只投递 min(len(p), window)）；行为示例见
// pkg/tunnel/mux/edge_test.go 的 TestWrite_BiggerThanWindow（该测试只 t.Log 记录了
// 70 KB 写入，**对返回的 n 不做任何断言**，因此它只是示例而非门禁）。
//
// 真正的门禁在本包与 iostream 包：TestWriteFull_LoopsOnShortWrite（构造 limit 短写
// writer）、TestTunnel_LargeBodyRoundTrip（经真 mux + 真加密断言 1 KB/60 KB/70 KB/
// 300 KB 往返逐字节一致）、TestTunnel_PlaintextLargeBodyRoundTrip（明文分支同理）。
// 任何忽略返回 n 的写入点都会**静默截断**——明文分支表现为响应体少一段且无任何错误
// 上抛，密文分支表现为对端解密 "unexpected EOF" 或 GCM 认证失败（数据损坏）。
// 本包的密文写入（EncryptChunk / sendRequestMeta / writeEncryptedResponse）都必须
// 走本函数，明文分支走 iostream.CopyFull（内部同为循环写足）。
//
// 若 w 返回 (n<=0, nil) 或 n > len(b)（违反 io.Writer 契约），返回 io.ErrShortWrite
// 而不是死循环或越界。
func writeFull(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(b) {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

// EncryptChunk 加密 single plaintext 块并写入 w。
// 使用 aad 作为 GCM 的额外认证数据，将密文绑定到特定上下文。
//
// 返回值语义（M3 订正，调用方请按此理解）：
//   - 成功：本次**已写足**的字节数 = 4（长度前缀）+ len(nonce|密文|tag)，恒等于
//     4 + len(sealed)；
//   - 失败：出错前**已完整写完的整段**字节数——长度前缀写失败返回 0，密文体写失败
//     返回 4（前缀已写足，密文体一个字节都没算）。注意 writeFull 内部的**部分**写入
//     不回报进度，故真实落盘字节数可能略小于该值；此计数仅供调用方累计/诊断，不是
//     精确的"实际写入字节数"。
//
// 长度前缀与密文体都经 writeFull 写足（w 短写时不静默截断）。
func (e *StreamEncryptor) EncryptChunk(plaintext []byte, w io.Writer, aad []byte) (int, error) {
	var aadBuf [64]byte
	if e.bound {
		aad = boundStreamAADInto(aadBuf[:0], aad, e.dir, e.seq)
		e.seq++
	}
	// 复用池化缓冲承载 [nonce | ciphertext | tag]（避免每块一次 ~64 KiB 堆分配）。
	nonceSize := e.gcm.NonceSize()
	need := nonceSize + len(plaintext) + e.gcm.Overhead()
	buf := getBuf(need)
	// nonce 单独生成后再拷入帧首：Seal 的 nonce 参数与 dst 分离（gosec G407 不以
	// 「池化缓冲切片」作为 nonce 来源；nonce 仍由 crypto/rand 填充）。
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		putBufCipher(buf)
		return 0, fmt.Errorf("encrypt stream: generate nonce: %w", err)
	}
	copy(buf[:nonceSize], nonce)
	// Seal 将密文+tag 追加到 nonce 之后，返回 [nonce | ciphertext | tag]（buf 容量足够）。
	sealed := e.gcm.Seal(buf[:nonceSize], nonce, plaintext, aad)
	total := 4 + len(sealed)
	binary.BigEndian.PutUint32(e.lenBuf, uint32(len(sealed)))
	if err := writeFull(w, e.lenBuf); err != nil {
		putBufCipher(buf)
		return 0, fmt.Errorf("encrypt stream: write length: %w", err)
	}
	if err := writeFull(w, sealed); err != nil {
		putBufCipher(buf)
		return 4, fmt.Errorf("encrypt stream: write chunk: %w", err)
	}
	putBufCipher(buf)
	return total, nil
}

// EncryptStream 使用流加密器从 r 中逐次读取并加密写入 w。
// 每个块使用 aad 作为 GCM 的额外认证数据。
// 返回写入 w 的总字节数。
//
// **分块语义**：每次 Read 的返回值就是一个密文块（≤ chunkSize），不再用
// io.ReadFull 聚合成固定 64 KiB 块。这样上游一次小写入（SSE event / handler
// Flush 后的一小段）会立即成为独立块送达对端，而不是等凑满 64 KiB 或 EOF；
// 大流量源（文件/网卡）一次 Read 仍会填满 chunkSize，吞吐路径不变。
func (e *StreamEncryptor) EncryptStream(r io.Reader, w io.Writer, aad []byte) (int64, error) {
	var written int64
	for {
		done, err := e.encryptNextChunk(r, w, aad, &written)
		if err != nil {
			return written, err
		}
		if done {
			return written, nil
		}
	}
}

// encryptNextChunk 读取一次（≤ chunkSize）并加密；done=true 表示流已结束。
// 拆出该 helper 只为把 gocognit 保持在阈值内（读/加密/EOF 三种收尾各自独立）。
func (e *StreamEncryptor) encryptNextChunk(r io.Reader, w io.Writer, aad []byte, written *int64) (bool, error) {
	buf := getBuf(e.chunkSize)
	n, readErr := r.Read(buf)
	if n == 0 {
		putBuf(buf, 0)
		switch {
		case readErr == io.EOF:
			return true, nil
		case readErr != nil:
			return false, fmt.Errorf("encrypt stream: read: %w", readErr)
		default:
			// Read 允许返回 (0, nil)：重试，避免空块。
			return false, nil
		}
	}

	nw, err := e.EncryptChunk(buf[:n], w, aad)
	*written += int64(nw)
	putBuf(buf, n)
	if err != nil {
		return false, err
	}
	if readErr != nil {
		if readErr == io.EOF {
			return true, nil
		}
		return false, fmt.Errorf("encrypt stream: read: %w", readErr)
	}
	return false, nil
}

// StreamDecryptor 封装 AES-256-GCM 流式解密。
type StreamDecryptor struct {
	gcm         cipher.AEAD
	maxChunkLen int
	lenBuf      []byte
	// v2 绑定：方向 + 已解密块序号；bound=false 时保持 v1 行为（零回归）。
	bound bool
	dir   Direction
	seq   uint64
}

// newStreamDecryptorAEAD 用已初始化的 AEAD 构造 v1 流解密器。
func newStreamDecryptorAEAD(aead cipher.AEAD, maxChunkLen int) *StreamDecryptor {
	return &StreamDecryptor{gcm: aead, maxChunkLen: maxChunkLen, lenBuf: make([]byte, 4)}
}

// newBoundStreamDecryptorAEAD 用已派生的方向 AEAD 构造 v2 绑定流解密器；seq 从 0 开始。
func newBoundStreamDecryptorAEAD(aead cipher.AEAD, dir Direction, maxChunkLen int) *StreamDecryptor {
	d := newStreamDecryptorAEAD(aead, maxChunkLen)
	d.bound = true
	d.dir = dir
	return d
}

// NewStreamDecryptor 创建流解密器（v1 帧）。
func NewStreamDecryptor(key []byte, maxChunkLen int) (*StreamDecryptor, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("decrypt stream: create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("decrypt stream: create gcm: %w", err)
	}
	return newStreamDecryptorAEAD(gcm, maxChunkLen), nil
}

// NewBoundStreamDecryptor 创建 v2 绑定流解密器（方向子密钥 + 单调块序号）。
// 与 NewBoundStreamEncryptor 的 dir 必须一致；乱序/重放/反射均认证失败。
func NewBoundStreamDecryptor(key []byte, maxChunkLen int, dir Direction) (*StreamDecryptor, error) {
	sub, err := deriveDirectionalKey(key, dir)
	if err != nil {
		return nil, err
	}
	d, err := NewStreamDecryptor(sub, maxChunkLen)
	if err != nil {
		return nil, err
	}
	d.bound = true
	d.dir = dir
	return d, nil
}

// DecryptChunk 从 r 中读取一个加密块并使用 aad 解密，将明文写入 w。
// aad 必须与加密时使用的 aad 一致，否则解密失败。
//
// 前提（M2）：`w.Write(plaintext)` 只调用一次且**不处理短写**（返回的 n 原样返回并
// 被 DecryptStream 累加）——若 w 短写，本块余下的明文会被静默丢弃。树内全部调用点
// 的 w 都是**不会短写**的 Writer（io.PipeWriter / bytes.Buffer：前者写满或返回错误，
// 后者恒全写），故当前不可达；对手写的短写 Writer（如直接传 mux.Stream），调用方
// 必须自行套一层循环写足（参考 iostream.WriteFull）后再交给本函数。
func (d *StreamDecryptor) DecryptChunk(r io.Reader, w io.Writer, aad []byte) (int, error) {
	if _, err := io.ReadFull(r, d.lenBuf); err != nil {
		return 0, fmt.Errorf("decrypt stream: read length: %w", err)
	}
	chunkLen := binary.BigEndian.Uint32(d.lenBuf)
	if chunkLen > uint32(d.maxChunkLen) {
		return 0, fmt.Errorf("decrypt stream: chunk too large: %d > %d", chunkLen, d.maxChunkLen)
	}

	chunk := getBuf(int(chunkLen))
	if _, err := io.ReadFull(r, chunk); err != nil {
		putBufCipher(chunk)
		return 0, fmt.Errorf("decrypt stream: read chunk: %w", err)
	}

	nonceSize := d.gcm.NonceSize()
	if len(chunk) < nonceSize || len(chunk)-nonceSize < d.gcm.Overhead() {
		putBufCipher(chunk)
		return 0, fmt.Errorf("decrypt stream: chunk too short")
	}

	nonce, ciphertext := chunk[:nonceSize], chunk[nonceSize:]
	var aadBuf [64]byte
	if d.bound {
		aad = boundStreamAADInto(aadBuf[:0], aad, d.dir, d.seq)
	}
	// 复用池化缓冲承载明文（避免每块一次 ~64 KiB 堆分配）；明文缓冲归还前清零。
	ptSize := len(ciphertext) - d.gcm.Overhead()
	ptBuf := getBuf(ptSize)
	plaintext, err := d.gcm.Open(ptBuf[:0], nonce, ciphertext, aad)
	putBufCipher(chunk)
	if err != nil {
		putBuf(ptBuf, ptSize)
		if d.bound {
			return 0, fmt.Errorf("decrypt stream v2 (dir=%d seq=%d): %w", d.dir, d.seq, err)
		}
		return 0, fmt.Errorf("decrypt stream: decrypt chunk: %w", err)
	}
	if d.bound {
		d.seq++
	}

	nw, err := w.Write(plaintext)
	putBuf(ptBuf, ptSize)
	if err != nil {
		return nw, fmt.Errorf("decrypt stream: write: %w", err)
	}
	return nw, nil
}

// DecryptStream 从 r 中读取并解密流，将明文写入 w。
// 每个块使用 aad 作为 GCM 的额外认证数据。
func (d *StreamDecryptor) DecryptStream(r io.Reader, w io.Writer, aad []byte) (int64, error) {
	var written int64
	for {
		nw, err := d.DecryptChunk(r, w, aad)
		written += int64(nw)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return written, nil
			}
			return written, err
		}
	}
}

// encryptStreamByProto 按协商的流帧版本加密：proto >= TunnelProtoV2 用绑定式
// （方向子密钥 + 单调序号），否则 v1。dir 仅 v2 使用。
func encryptStreamByProto(key []byte, r io.Reader, w io.Writer, aad []byte, dir Direction, proto int) (int64, error) {
	if proto >= TunnelProtoV2 {
		e, err := NewBoundStreamEncryptor(key, DefaultChunkSize, dir)
		if err != nil {
			return 0, err
		}
		return e.EncryptStream(r, w, aad)
	}
	return EncryptStream(key, r, w, aad)
}

// decryptStreamByProto 按协商的流帧版本解密（与 encryptStreamByProto 对称）。
func decryptStreamByProto(key []byte, r io.Reader, w io.Writer, aad []byte, dir Direction, proto int) (int64, error) {
	if proto >= TunnelProtoV2 {
		d, err := NewBoundStreamDecryptor(key, DefaultChunkSize+64, dir)
		if err != nil {
			return 0, err
		}
		return d.DecryptStream(r, w, aad)
	}
	return DecryptStream(key, r, w, aad)
}
