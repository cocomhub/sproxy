// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cipherstream

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// AuthenticatedEnvelope 是归档级分块 AEAD 流格式（与旧 cipherstream 帧格式隔离）：
//
//	Header: magic || version(1B=1) || cipher(1B=1=AES-256-GCM) || chunkSize(4B BE) || prefix(8B random)
//	Frame:  [4B BE bodyLen][1B flags(bit0=final)][ciphertext][16B tag]
//	Nonce:  prefix(8B) || counter(4B BE，从 0 递增)
//	AAD:    header || counter(4B BE) || flags(1B)
//
// 与旧格式的区别：块号/末块标志/完整头进入 AAD（防重排/截断/降级），读取端强制末块标记且拒绝
// 末块后的任何尾随字节；密钥必须为 32B 原始 AES-256 密钥（不做 KDF）。
const (
	aeadVersion1    = byte(1)
	aeadCipherV1    = byte(1)
	aeadNonceLen    = 12
	aeadTagLen      = 16
	aeadPrefix      = 8
	aeadHeaderExtra = 1 + 1 + 4 + aeadPrefix
)

const (
	aeadFlagFinal byte = 1 << 0
	aeadFlagsMask byte = aeadFlagFinal
)

// AEADConfig 描述归档级 AEAD 流参数。
type AEADConfig struct {
	// Magic 是调用方域分隔魔数（非空，不能与其它格式混用）。
	Magic []byte
	// ChunkSize 是明文块大小（默认 64 KiB，最大 MaxHeaderChunk）。
	ChunkSize int
	// Label 是错误信息前缀。
	Label string
}

func (c AEADConfig) chunkSize() (int, error) {
	sz := c.ChunkSize
	if sz <= 0 {
		sz = DefaultChunkSize
	}
	if sz > MaxHeaderChunk {
		return 0, fmt.Errorf("%s: 块大小 %d 超过上限 %d", c.label(), sz, MaxHeaderChunk)
	}
	return sz, nil
}

func (c AEADConfig) label() string {
	if c.Label == "" {
		return "aead-stream"
	}
	return c.Label
}

func (c AEADConfig) headerLen() int {
	return len(c.Magic) + aeadHeaderExtra
}

func (c AEADConfig) newGCM(key []byte) (cipher.AEAD, error) {
	if len(c.Magic) == 0 {
		return nil, fmt.Errorf("%s: 魔数不能为空", c.label())
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("%s: 密钥必须 32B", c.label())
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.label(), err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.label(), err)
	}
	return gcm, nil
}

func aeadNonce(prefix []byte, counter uint32) []byte {
	nonce := make([]byte, aeadNonceLen)
	copy(nonce, prefix)
	binary.BigEndian.PutUint32(nonce[aeadPrefix:], counter)
	return nonce
}

func aeadAAD(header []byte, counter uint32, flags byte) []byte {
	aad := make([]byte, len(header)+5)
	copy(aad, header)
	binary.BigEndian.PutUint32(aad[len(header):], counter)
	aad[len(header)+4] = flags
	return aad
}

// AEADWriter 是认证分块流的写端（Close 必须调用以写出末块并认证结束）。
type AEADWriter struct {
	gcm     cipher.AEAD
	w       io.Writer
	buf     bytes.Buffer
	chunk   int
	header  []byte
	prefix  []byte
	counter uint32
	closed  bool
	label   string
}

// NewAEADWriter 写入认证流头并返回写端。
func NewAEADWriter(key []byte, w io.Writer, cfg AEADConfig) (*AEADWriter, error) {
	gcm, err := cfg.newGCM(key)
	if err != nil {
		return nil, err
	}
	chunk, err := cfg.chunkSize()
	if err != nil {
		return nil, err
	}
	prefix := make([]byte, aeadPrefix)
	if _, err := rand.Read(prefix); err != nil {
		return nil, fmt.Errorf("%s: 生成随机前缀失败: %w", cfg.label(), err)
	}
	header := make([]byte, 0, cfg.headerLen())
	header = append(header, cfg.Magic...)
	header = append(header, aeadVersion1, aeadCipherV1)
	var sz [4]byte
	binary.BigEndian.PutUint32(sz[:], uint32(chunk))
	header = append(header, sz[:]...)
	header = append(header, prefix...)
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &AEADWriter{gcm: gcm, w: w, chunk: chunk, header: header, prefix: prefix, label: cfg.label()}, nil
}

func (w *AEADWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fmt.Errorf("%s: 已关闭", w.label)
	}
	w.buf.Write(p)
	for w.buf.Len() > w.chunk {
		block := make([]byte, w.chunk)
		if _, err := io.ReadFull(&w.buf, block); err != nil {
			return 0, err
		}
		if err := w.writeFrame(block, false); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (w *AEADWriter) writeFrame(plain []byte, final bool) error {
	if w.counter == ^uint32(0) {
		return fmt.Errorf("%s: 块计数溢出", w.label)
	}
	var flags byte
	if final {
		flags = aeadFlagFinal
	}
	nonce := aeadNonce(w.prefix, w.counter)
	ct := w.gcm.Seal(nil, nonce, plain, aeadAAD(w.header, w.counter, flags))
	bodyLen := 1 + len(ct)
	frame := make([]byte, 4+bodyLen)
	binary.BigEndian.PutUint32(frame[:4], uint32(bodyLen))
	frame[4] = flags
	copy(frame[5:], ct)
	if _, err := w.w.Write(frame); err != nil {
		return err
	}
	w.counter++
	return nil
}

// Close 写出末块（无数据时也写一个空末块）并认证结束；不关闭底层 writer。
func (w *AEADWriter) Close() error {
	if w.closed {
		return nil
	}
	plain := make([]byte, w.buf.Len())
	copy(plain, w.buf.Bytes())
	w.buf.Reset()
	if err := w.writeFrame(plain, true); err != nil {
		return err
	}
	w.closed = true
	return nil
}

// AEADReader 是认证分块流的读端（只在完整校验末块标记后返回 io.EOF）。
type AEADReader struct {
	gcm     cipher.AEAD
	r       io.Reader
	chunk   int
	header  []byte
	prefix  []byte
	counter uint32
	pending []byte
	done    bool
	label   string
}

// NewAEADReader 校验并解析认证流头。
func NewAEADReader(key []byte, r io.Reader, cfg AEADConfig) (*AEADReader, error) {
	gcm, err := cfg.newGCM(key)
	if err != nil {
		return nil, err
	}
	header := make([]byte, cfg.headerLen())
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, fmt.Errorf("%s: 读取加密头失败: %w", cfg.label(), err)
	}
	if !bytes.Equal(header[:len(cfg.Magic)], cfg.Magic) {
		return nil, fmt.Errorf("%s: 非加密格式（魔数不匹配）", cfg.label())
	}
	rest := header[len(cfg.Magic):]
	if rest[0] != aeadVersion1 {
		return nil, fmt.Errorf("%s: 不支持的版本 %d", cfg.label(), rest[0])
	}
	if rest[1] != aeadCipherV1 {
		return nil, fmt.Errorf("%s: 不支持的加密算法 %d", cfg.label(), rest[1])
	}
	chunk := int(binary.BigEndian.Uint32(rest[2:6]))
	if chunk <= 0 || chunk > MaxHeaderChunk {
		return nil, fmt.Errorf("%s: 非法块大小 %d", cfg.label(), chunk)
	}
	prefix := make([]byte, aeadPrefix)
	copy(prefix, rest[6:6+aeadPrefix])
	return &AEADReader{gcm: gcm, r: r, chunk: chunk, header: header, prefix: prefix, label: cfg.label()}, nil
}

func (r *AEADReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) == 0 {
		if r.done {
			return 0, io.EOF
		}
		if err := r.readFrame(); err != nil {
			if errors.Is(err, io.EOF) {
				r.done = true
				return 0, io.EOF
			}
			return 0, err
		}
		if len(r.pending) == 0 {
			return 0, io.EOF
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func (r *AEADReader) readFrame() error {
	flags, ct, err := r.readFrameBody()
	if err != nil {
		return err
	}
	final := flags&aeadFlagFinal != 0
	plain, err := r.decryptFrame(flags, ct)
	if err != nil {
		return err
	}
	r.counter++
	r.pending = plain
	if !final {
		if len(plain) == 0 {
			return fmt.Errorf("%s: 非法空非末块", r.label)
		}
		return nil
	}
	if err := r.ensureNoTrailing(); err != nil {
		return err
	}
	r.done = true
	if len(plain) == 0 {
		return io.EOF
	}
	return nil
}

func (r *AEADReader) readFrameBody() (byte, []byte, error) {
	var ln [4]byte
	if _, err := io.ReadFull(r.r, ln[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return 0, nil, errors.New("缺少末块标记（归档不完整）")
		}
		return 0, nil, fmt.Errorf("%s: 读取块长失败: %w", r.label, err)
	}
	bodyLen := int(binary.BigEndian.Uint32(ln[:]))
	if bodyLen < 1+aeadTagLen || bodyLen > 1+r.chunk+aeadTagLen {
		return 0, nil, fmt.Errorf("%s: 非法密文块长 %d", r.label, bodyLen)
	}
	body := make([]byte, bodyLen)
	if _, err := io.ReadFull(r.r, body); err != nil {
		return 0, nil, fmt.Errorf("%s: 读取密文块失败: %w", r.label, err)
	}
	flags := body[0]
	if flags & ^aeadFlagsMask != 0 {
		return 0, nil, fmt.Errorf("%s: 非法块标志 %d", r.label, flags)
	}
	return flags, body[1:], nil
}

func (r *AEADReader) decryptFrame(flags byte, ct []byte) ([]byte, error) {
	if r.counter == ^uint32(0) {
		return nil, fmt.Errorf("%s: 块计数溢出", r.label)
	}
	nonce := aeadNonce(r.prefix, r.counter)
	plain, err := r.gcm.Open(nil, nonce, ct, aeadAAD(r.header, r.counter, flags))
	if err != nil {
		return nil, fmt.Errorf("%s: 解密失败（密钥错或密文篡改/重排）: %w", r.label, err)
	}
	return plain, nil
}

func (r *AEADReader) ensureNoTrailing() error {
	var extra [1]byte
	n, err := r.r.Read(extra[:])
	if n > 0 {
		return fmt.Errorf("%s: 末块后存在多余字节", r.label)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: 检查末块尾随数据失败: %w", r.label, err)
	}
	return nil
}
