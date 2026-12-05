// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
)

// tunnelCrypto 缓存「同一隧道 key 的 AES-GCM 实例」：每个请求原需多次
// `aes.NewCipher`（key schedule）+ `cipher.NewGCM` + v2 方向子密钥 HKDF
// （meta 加解密 + 流加解密各一次）。对短请求（API 调用、小文件）这些固定的
// 加密初始化开销占比很高（profile：gcm.New/aes.New/sha256 合计约 30% 分配）。
//
// 语义不变：
//   - meta 与 v1 流共用 base AEAD（AAD 区分上下文，nonce 每次随机）；
//   - v2 流按方向缓存在 dirs（`deriveDirectionalKey` 结果），**序号仍由每个
//     StreamEncryptor/Decryptor 各自从 0 开始**（缓存的是 AEAD，不是序号状态）。
//
// 并发：`cipher.AEAD` 的 Seal/Open 无内部可变状态（nonce 由调用方提供），可跨
// goroutine 共享；缓存自身用 mu 保护。key 变化（会话密钥轮换）时整组重建。
type tunnelCrypto struct {
	mu   sync.Mutex
	key  []byte
	base cipher.AEAD
	dirs map[Direction]cipher.AEAD
}

// newTunnelCrypto 创建空缓存（首次使用时按传入 key 初始化）。
func newTunnelCrypto() *tunnelCrypto {
	return &tunnelCrypto{dirs: make(map[Direction]cipher.AEAD, 2)}
}

// ensureLocked 在 key 变化时重建 base AEAD 与方向缓存（调用方持 c.mu）。
func (c *tunnelCrypto) ensureLocked(key []byte) error {
	if c.base != nil && bytes.Equal(c.key, key) {
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("tunnel crypto: create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("tunnel crypto: create gcm: %w", err)
	}
	c.key = append(c.key[:0], key...)
	c.base = gcm
	clear(c.dirs)
	return nil
}

// baseAEAD 返回 key 对应的 v1 AEAD（meta / v1 流共用）。
func (c *tunnelCrypto) baseAEAD(key []byte) (cipher.AEAD, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureLocked(key); err != nil {
		return nil, err
	}
	return c.base, nil
}

// dirAEAD 返回 v2 方向子密钥对应的 AEAD（按 key+dir 缓存）。
func (c *tunnelCrypto) dirAEAD(key []byte, dir Direction) (cipher.AEAD, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureLocked(key); err != nil {
		return nil, err
	}
	if a, ok := c.dirs[dir]; ok {
		return a, nil
	}
	sub, err := deriveDirectionalKey(key, dir)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(sub)
	if err != nil {
		return nil, fmt.Errorf("tunnel crypto: create dir cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("tunnel crypto: create dir gcm: %w", err)
	}
	c.dirs[dir] = gcm
	return gcm, nil
}

// encryptMeta 用缓存的 base AEAD 加密 metadata（格式与 Encrypt 完全一致）。
func (c *tunnelCrypto) encryptMeta(key, plaintext, aad []byte) ([]byte, error) {
	if c == nil {
		return Encrypt(key, plaintext, aad)
	}
	gcm, err := c.baseAEAD(key)
	if err != nil {
		return nil, err
	}
	return sealWithAEAD(gcm, plaintext, aad)
}

// decryptMeta 用缓存的 base AEAD 解密 metadata（格式与 Decrypt 完全一致）。
func (c *tunnelCrypto) decryptMeta(key, data, aad []byte) ([]byte, error) {
	if c == nil {
		return Decrypt(key, data, aad)
	}
	gcm, err := c.baseAEAD(key)
	if err != nil {
		return nil, err
	}
	return openWithAEAD(gcm, data, aad)
}

// encryptStream 按协商版本加密流：v2 用缓存的方向子密钥（每流序号仍从 0 开始），
// v1 用 base AEAD。nil 接收者回退包级函数（兼容测试中的零值 Tunnel）。
func (c *tunnelCrypto) encryptStream(key []byte, r io.Reader, w io.Writer, aad []byte, dir Direction, proto int) (int64, error) {
	if c == nil {
		return encryptStreamByProto(key, r, w, aad, dir, proto)
	}
	if proto >= TunnelProtoV2 {
		gcm, err := c.dirAEAD(key, dir)
		if err != nil {
			return 0, err
		}
		return newBoundStreamEncryptorAEAD(gcm, dir, DefaultChunkSize).EncryptStream(r, w, aad)
	}
	gcm, err := c.baseAEAD(key)
	if err != nil {
		return 0, err
	}
	return newStreamEncryptorAEAD(gcm, DefaultChunkSize).EncryptStream(r, w, aad)
}

// decryptStream 与 encryptStream 对称。
func (c *tunnelCrypto) decryptStream(key []byte, r io.Reader, w io.Writer, aad []byte, dir Direction, proto int) (int64, error) {
	if c == nil {
		return decryptStreamByProto(key, r, w, aad, dir, proto)
	}
	if proto >= TunnelProtoV2 {
		gcm, err := c.dirAEAD(key, dir)
		if err != nil {
			return 0, err
		}
		return newBoundStreamDecryptorAEAD(gcm, dir, DefaultChunkSize+64).DecryptStream(r, w, aad)
	}
	gcm, err := c.baseAEAD(key)
	if err != nil {
		return 0, err
	}
	return newStreamDecryptorAEAD(gcm, DefaultChunkSize+64).DecryptStream(r, w, aad)
}

// encodeMetaFrame 用缓存的 base AEAD 生成 metadata 帧（[4B len][nonce|ct|tag]），
// 与 encodeMetadataFrame 逐字节同格式。nil 接收者回退包级实现。
func (c *tunnelCrypto) encodeMetaFrame(key, metadataJSON []byte) ([]byte, error) {
	if c == nil {
		return encodeMetadataFrame(key, metadataJSON)
	}
	encMeta, err := c.encryptMeta(key, metadataJSON, []byte(AADMeta))
	if err != nil {
		return nil, fmt.Errorf("encrypt metadata: %w", err)
	}
	buf := make([]byte, 4+len(encMeta))
	binary.BigEndian.PutUint32(buf[:4], uint32(len(encMeta)))
	copy(buf[4:], encMeta)
	return buf, nil
}

// decodeMetaFrame 读取 [4B len][nonce|ct|tag] 并用缓存的 base AEAD 解密。
func (c *tunnelCrypto) decodeMetaFrame(r io.Reader, key []byte) ([]byte, error) {
	if c == nil {
		return decodeMetadataFrame(r, key)
	}
	encMeta, err := readEncMeta(r)
	if err != nil {
		return nil, err
	}
	return c.decryptMeta(key, encMeta, []byte(AADMeta))
}

// newEncryptor 创建（未开始加密的）流加密器，供「meta + 首块 body 合并写」复用，
// 后续块用同一个实例继续（v2 序号连续）。nil 接收者回退包级构造。
func (c *tunnelCrypto) newEncryptor(key []byte, dir Direction, proto int) (*StreamEncryptor, error) {
	if c == nil {
		if proto >= TunnelProtoV2 {
			return NewBoundStreamEncryptor(key, DefaultChunkSize, dir)
		}
		return NewStreamEncryptor(key, DefaultChunkSize)
	}
	if proto >= TunnelProtoV2 {
		gcm, err := c.dirAEAD(key, dir)
		if err != nil {
			return nil, err
		}
		return newBoundStreamEncryptorAEAD(gcm, dir, DefaultChunkSize), nil
	}
	gcm, err := c.baseAEAD(key)
	if err != nil {
		return nil, err
	}
	return newStreamEncryptorAEAD(gcm, DefaultChunkSize), nil
}

// sealWithAEAD / openWithAEAD 是 Encrypt/Decrypt 的 AEAD 版本（随机 nonce 前置）。
func sealWithAEAD(gcm cipher.AEAD, plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	return gcm.Seal(nonce, nonce, plaintext, aad), nil
}

func openWithAEAD(gcm cipher.AEAD, data, aad []byte) ([]byte, error) {
	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return nil, fmt.Errorf("ciphertext too short")
	}
	nonce, ciphertext := data[:nonceSize], data[nonceSize:]
	return gcm.Open(nil, nonce, ciphertext, aad)
}
