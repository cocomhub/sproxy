// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestTunnelCrypto_KeyRotationRebuilds 锁定缓存按 key 失效：切换 key 后旧 AEAD 不得继续
// 生效（会话密钥轮换场景），新 key 的加解密必须自洽。
func TestTunnelCrypto_KeyRotationRebuilds(t *testing.T) {
	t.Parallel()
	c := newTunnelCrypto()
	k1 := bytes.Repeat([]byte{0x11}, 32)
	k2 := bytes.Repeat([]byte{0x22}, 32)
	aad := []byte(AADMeta)

	ct1, err := c.encryptMeta(k1, []byte("hello"), aad)
	if err != nil {
		t.Fatalf("encryptMeta(k1): %v", err)
	}
	if _, derr := c.decryptMeta(k1, ct1, aad); derr != nil {
		t.Fatalf("decryptMeta(k1): %v", derr)
	}
	// 换成 k2：缓存必须重建，旧密文不能再被解开。
	if _, derr := c.decryptMeta(k2, ct1, aad); derr == nil {
		t.Fatal("切换 key 后旧密文不应解密成功（缓存未重建）")
	}
	ct2, err := c.encryptMeta(k2, []byte("world"), aad)
	if err != nil {
		t.Fatalf("encryptMeta(k2): %v", err)
	}
	got, err := c.decryptMeta(k2, ct2, aad)
	if err != nil || string(got) != "world" {
		t.Fatalf("decryptMeta(k2) = %q, %v", got, err)
	}
	// k1 的旧密文在缓存重建后仍不能用 k2 解（反向验证）。
	if _, derr := c.decryptMeta(k1, ct1, aad); derr != nil {
		t.Fatalf("decryptMeta(k1) 回切应成功: %v", derr)
	}
}

// TestTunnelCrypto_DirIsolation 锁定缓存只缓存 AEAD：v2 方向子密钥仍生效，
// 反方向解密必须失败（与 stream_binding_test 的语义一致）。
func TestTunnelCrypto_DirIsolation(t *testing.T) {
	t.Parallel()
	c := newTunnelCrypto()
	key := bytes.Repeat([]byte{0x33}, 32)
	aad := []byte(AADStream)

	var ct bytes.Buffer
	if _, err := c.encryptStream(key, strings.NewReader("hello"), &ct, aad, DirClientToServer, TunnelProtoV2); err != nil {
		t.Fatalf("encryptStream: %v", err)
	}
	if _, err := c.decryptStream(key, bytes.NewReader(ct.Bytes()), io.Discard, aad, DirServerToClient, TunnelProtoV2); err == nil {
		t.Fatal("反方向解密应失败（方向子密钥未进 AAD/key）")
	}
	got := new(bytes.Buffer)
	if _, err := c.decryptStream(key, bytes.NewReader(ct.Bytes()), got, aad, DirClientToServer, TunnelProtoV2); err != nil {
		t.Fatalf("同方向解密: %v", err)
	}
	if got.String() != "hello" {
		t.Fatalf("plaintext = %q, want hello", got.String())
	}
}

// TestLocalHandlerAndClient_EnableCryptoCache 锁定经典 /tunnel 路径也启用 AEAD 缓存
// （与 mux Tunnel 共用 tunnelCrypto）；零值 Handler/Client 的回退语义保持不变。
func TestLocalHandlerAndClient_EnableCryptoCache(t *testing.T) {
	t.Parallel()
	h, ok := NewLocalHandler(nil, http.NotFoundHandler(), nil).(*Handler)
	if !ok {
		t.Fatal("NewLocalHandler 返回类型不是 *Handler")
	}
	if h.crypto == nil {
		t.Fatal("经典 Handler 未启用 AEAD 缓存")
	}
	c, err := NewClient(strings.Repeat("ab", 32), "http://127.0.0.1:1", time.Second, nil)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c.crypto == nil {
		t.Fatal("经典 Client 未启用 AEAD 缓存")
	}
}
