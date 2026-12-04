// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"testing"
)

// TestBoundStream_RejectsReorderReplayReflection 锁定 v2 流帧的三项完整性保证：
//
//   - 乱序：交换两个密文块 ⇒ 第二块在 seq=0 位置认证失败；
//   - 重放：同一密文块喂两次 ⇒ 第二次 seq 不匹配；
//   - 反射：c2s 密文用 s2c 密钥解密 ⇒ 密钥/AAD 不匹配。
//
// 背景：v1 每块独立随机 nonce + 固定 AAD，块之间无序号绑定；不可信中继
// （mesh 多跳的 X 节点）可静默重排/重放密文块而 AEAD 仍然通过。
func TestBoundStream_RejectsReorderReplayReflection(t *testing.T) {
	t.Parallel()

	enc, err := NewBoundStreamEncryptor(testKey, DefaultChunkSize, DirClientToServer)
	if err != nil {
		t.Fatalf("NewBoundStreamEncryptor: %v", err)
	}
	var chunkA, chunkB bytes.Buffer
	if _, err := enc.EncryptChunk([]byte("AAAA"), &chunkA, []byte(AADStream)); err != nil {
		t.Fatalf("encrypt A: %v", err)
	}
	if _, err := enc.EncryptChunk([]byte("BBBB"), &chunkB, []byte(AADStream)); err != nil {
		t.Fatalf("encrypt B: %v", err)
	}

	newDec := func(dir Direction) *StreamDecryptor {
		d, derr := NewBoundStreamDecryptor(testKey, DefaultChunkSize+64, dir)
		if derr != nil {
			t.Fatalf("NewBoundStreamDecryptor: %v", derr)
		}
		return d
	}

	t.Run("正常顺序可解", func(t *testing.T) {
		t.Parallel()
		d := newDec(DirClientToServer)
		var out bytes.Buffer
		if _, derr := d.DecryptChunk(bytes.NewReader(chunkA.Bytes()), &out, []byte(AADStream)); derr != nil {
			t.Fatalf("chunk A: %v", derr)
		}
		if _, derr := d.DecryptChunk(bytes.NewReader(chunkB.Bytes()), &out, []byte(AADStream)); derr != nil {
			t.Fatalf("chunk B: %v", derr)
		}
		if got := out.String(); got != "AAAABBBB" {
			t.Fatalf("明文 = %q", got)
		}
	})

	t.Run("乱序拒绝", func(t *testing.T) {
		t.Parallel()
		d := newDec(DirClientToServer)
		var out bytes.Buffer
		if _, derr := d.DecryptChunk(bytes.NewReader(chunkB.Bytes()), &out, []byte(AADStream)); derr == nil {
			t.Fatal("把 B 放在 seq=0 必须认证失败")
		}
	})

	t.Run("重放拒绝", func(t *testing.T) {
		t.Parallel()
		d := newDec(DirClientToServer)
		var out bytes.Buffer
		if _, derr := d.DecryptChunk(bytes.NewReader(chunkA.Bytes()), &out, []byte(AADStream)); derr != nil {
			t.Fatalf("首块应成功: %v", derr)
		}
		if _, derr := d.DecryptChunk(bytes.NewReader(chunkA.Bytes()), &out, []byte(AADStream)); derr == nil {
			t.Fatal("同一块重放必须认证失败（seq 已推进）")
		}
	})

	t.Run("反射拒绝", func(t *testing.T) {
		t.Parallel()
		d := newDec(DirServerToClient)
		var out bytes.Buffer
		if _, derr := d.DecryptChunk(bytes.NewReader(chunkA.Bytes()), &out, []byte(AADStream)); derr == nil {
			t.Fatal("c2s 密文用 s2c 方向解密必须失败")
		}
	})

	t.Run("v1 解密器不能解 v2 块", func(t *testing.T) {
		t.Parallel()
		d, derr := NewStreamDecryptor(testKey, DefaultChunkSize+64)
		if derr != nil {
			t.Fatalf("NewStreamDecryptor: %v", derr)
		}
		var out bytes.Buffer
		if _, derr := d.DecryptChunk(bytes.NewReader(chunkA.Bytes()), &out, []byte(AADStream)); derr == nil {
			t.Fatal("v1 解密器不应接受 v2 密文（密钥/AAD 已绑定方向与序号）")
		}
	})
}

// TestBoundStreamStream_RoundTrip 对比 EncryptStream/DecryptStream 的整段行为
// （多块 + 序号连续推进），确保 v2 在流式路径上同样可用。
func TestBoundStreamStream_RoundTrip(t *testing.T) {
	t.Parallel()

	plain := bytes.Repeat([]byte("0123456789abcdef"), 20000) // 320 KB ≈ 5 块
	var cipher bytes.Buffer
	enc, err := NewBoundStreamEncryptor(testKey, DefaultChunkSize, DirServerToClient)
	if err != nil {
		t.Fatalf("NewBoundStreamEncryptor: %v", err)
	}
	if _, werr := enc.EncryptStream(bytes.NewReader(plain), &cipher, []byte(AADStream)); werr != nil {
		t.Fatalf("EncryptStream: %v", werr)
	}

	dec, err := NewBoundStreamDecryptor(testKey, DefaultChunkSize+64, DirServerToClient)
	if err != nil {
		t.Fatalf("NewBoundStreamDecryptor: %v", err)
	}
	var got bytes.Buffer
	if _, derr := dec.DecryptStream(bytes.NewReader(cipher.Bytes()), &got, []byte(AADStream)); derr != nil {
		t.Fatalf("DecryptStream: %v", derr)
	}
	if !bytes.Equal(got.Bytes(), plain) {
		t.Fatalf("往返不一致: got %d bytes want %d", got.Len(), len(plain))
	}
}
