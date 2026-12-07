// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package shardseal

// reencrypt_chunk_test.go 钉住「v1 随机档也能单块修复」的判据（2026-12-07 用户指出）：
// meta 已记录 blob 名与明文区间，因此**不要求逐字节复现**——重新加密（v1 随机 nonce/gap）
// 后只要把新的密文摘要与 blocklet 定位写回 meta，该块就能正常解密。

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"testing"
)

// TestReencryptChunk_V1DecryptsBackToPlain v1 档：新密文与原名不同，但解密回原文。
func TestReencryptChunk_V1DecryptsBackToPlain(t *testing.T) {
	t.Parallel()
	secret := []byte("v1-repair-test-volume-key-01")
	plain := bytes.Repeat([]byte("v1-fresh-"), 5000)
	res, err := EncryptShardsBytes(plain, "x.bin", t.TempDir(), secret, DefaultBlockPolicy(), 0, AlgoV1GCM)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if len(res.Meta.Chunks) == 0 {
		t.Fatal("夹具应有分块")
	}
	chunk := res.Meta.Chunks[0]
	if chunk.OrigSize <= 0 || chunk.OrigSize > int64(len(plain)) {
		t.Fatalf("分块大小异常：%d", chunk.OrigSize)
	}
	chunkPlain := plain[chunk.Offset : chunk.Offset+chunk.OrigSize]
	bls := blockletsOfMetaChunk(chunk)

	fresh, ferr := ReencryptChunk(secret, AlgoV1GCM, mustHex(t, res.Meta.Original.SHA256), mustB64(t, res.Meta.Salt),
		int64(chunk.Index), chunkPlain, bls)
	if ferr != nil {
		t.Fatalf("ReencryptChunk(v1): %v", ferr)
	}
	// v1 的 gap/padding 随机 ⇒ 密文长度会与旧块略有差异（不是等长重写）；
	// 只要 meta 的 EncSize 一并更新即可（下面断言返回值给出了新长度）。
	if fresh.EncSize != int64(len(fresh.Blob)) || fresh.EncSize <= 0 {
		t.Fatalf("EncSize 应与新 blob 一致：got %d len %d", fresh.EncSize, len(fresh.Blob))
	}
	// 解密回原文（用新 blocklet 定位 + 新 blob）。
	key, kerr := DeriveKey(secret, mustB64(t, res.Meta.Salt), AlgoV1GCM)
	if kerr != nil {
		t.Fatalf("derive: %v", kerr)
	}
	blockOffset := blockFirstUsed(bls)
	for _, bi := range fresh.Blocklets {
		seg := fresh.Blob[bi.EncOffset : bi.EncOffset+bi.EncSize]
		got, derr := DecryptBlockletSegmentStandalone(key, seg, bi, blockOffset)
		if derr != nil {
			t.Fatalf("解密 blocklet 失败: %v", derr)
		}
		want := chunkPlain[bi.Offset-blockOffset : bi.Offset-blockOffset+bi.Size]
		if !bytes.Equal(got, want) {
			t.Fatalf("blocklet 内容不一致（got %d want %d）", len(got), len(want))
		}
	}
	if fresh.EncSHA256 == "" || fresh.EncMD5 == "" || fresh.EncCRC32 == "" {
		t.Fatal("必须给出新的密文摘要（供写回 meta）")
	}
}

// TestReencryptChunk_V2IsBitIdentical 收敛档：新密文与原名逐字节一致（可继续走「meta 不变」路径）。
func TestReencryptChunk_V2IsBitIdentical(t *testing.T) {
	t.Parallel()
	secret := []byte("v1-repair-test-volume-key-01")
	plain := bytes.Repeat([]byte("v2-same-"), 5000)
	res, err := EncryptShardsBytes(plain, "y.bin", t.TempDir(), secret, DefaultBlockPolicy(), 0, AlgoV2GCM)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	chunk := res.Meta.Chunks[0]
	chunkPlain := plain[chunk.Offset : chunk.Offset+chunk.OrigSize]
	fresh, ferr := ReencryptChunk(secret, AlgoV2GCM, mustHex(t, res.Meta.Original.SHA256), mustB64(t, res.Meta.Salt),
		int64(chunk.Index), chunkPlain, blockletsOfMetaChunk(chunk))
	if ferr != nil {
		t.Fatalf("ReencryptChunk(v2): %v", ferr)
	}
	if fresh.EncSHA256 != chunk.EncSHA256 || int64(len(fresh.Blob)) != chunk.EncSize {
		t.Fatalf("收敛档必须逐字节复现：got %s want %s", fresh.EncSHA256, chunk.EncSHA256)
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex: %v", err)
	}
	return b
}

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	return b
}

func blockletsOfMetaChunk(ci ChunkInfo) []Blocklet {
	out := make([]Blocklet, 0, len(ci.Blocklets))
	for _, b := range ci.Blocklets {
		out = append(out, Blocklet{Offset: b.Offset, Size: b.Size})
	}
	return out
}
