// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package shardseal

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// TestNewEmptyMeta_MetaOnlyRoundtrip 锁定零字节文件的合法 Meta：无分块、SHA-256 为
// 空内容哈希；可经统一格式 meta blob 加密/解密往返并通过 validateMeta。
func TestNewEmptyMeta_MetaOnlyRoundtrip(t *testing.T) {
	t.Parallel()
	secret := []byte("empty-meta-secret")
	m, cerr := NewEmptyMeta(secret, "empty.bin", testPolicy(), AlgoV1GCM)
	if cerr != nil {
		t.Fatalf("NewEmptyMeta: %v", cerr)
	}
	if m.Original.Size != 0 || len(m.Chunks) != 0 || len(m.Original.SHA256) != 64 {
		t.Fatalf("空文件 meta 字段不符: size=%d chunks=%d sha=%q", m.Original.Size, len(m.Chunks), m.Original.SHA256)
	}
	if m.Original.SHA256 != Hash256(nil) {
		t.Fatalf("空文件 SHA-256=%q want %q", m.Original.SHA256, Hash256(nil))
	}
	if verr := validateMeta(m); verr != nil {
		t.Fatalf("validateMeta 应允许空文件（无分块）: %v", verr)
	}
	salt, serr := base64.StdEncoding.DecodeString(m.Salt)
	if serr != nil || len(salt) == 0 {
		t.Fatalf("盐非法: %v", serr)
	}
	key, kerr := DeriveKey(secret, salt, AlgoV1GCM)
	if kerr != nil {
		t.Fatalf("DeriveKey: %v", kerr)
	}
	raw, jerr := json.Marshal(m)
	if jerr != nil {
		t.Fatalf("marshal meta: %v", jerr)
	}
	blob, eerr := EncryptMetaJSON(key, salt, raw, 512, false)
	if eerr != nil {
		t.Fatalf("EncryptMetaJSON: %v", eerr)
	}
	plain, derr := DecryptMetaStandalone(secret, blob)
	if derr != nil {
		t.Fatalf("DecryptMetaStandalone: %v", derr)
	}
	var back Meta
	if uerr := json.Unmarshal(plain, &back); uerr != nil {
		t.Fatalf("unmarshal meta: %v", uerr)
	}
	if back.Original.Size != 0 || len(back.Chunks) != 0 || back.Original.SHA256 != Hash256(nil) {
		t.Fatalf("往返后空 meta 不符: %+v", back)
	}
	if err := validateMeta(&back); err != nil {
		t.Fatalf("往返后 validateMeta: %v", err)
	}
}

// TestValidateMeta_EmptyInvariant：空文件不得带分块，非空文件不得无分块（双向 fail-closed）。
func TestValidateMeta_EmptyInvariant(t *testing.T) {
	t.Parallel()
	m, err := NewEmptyMeta([]byte("secret"), "empty.bin", testPolicy(), AlgoV1GCM)
	if err != nil {
		t.Fatal(err)
	}
	badChunk := *m
	badChunk.Chunks = []ChunkInfo{{Index: 0, FileName: "blob", Offset: 0, OrigSize: 1}}
	if err := validateMeta(&badChunk); err == nil || !strings.Contains(err.Error(), "零字节") {
		t.Fatalf("空文件带分块应拒绝: %v", err)
	}
	badSize := *m
	badSize.Original.Size = 1
	if err := validateMeta(&badSize); err == nil || !strings.Contains(err.Error(), "无分块") {
		t.Fatalf("非空文件无分块应拒绝: %v", err)
	}
	if _, err := NewEmptyMeta([]byte("secret"), "empty.bin", testPolicy(), AlgoVersion(0)); err == nil {
		t.Fatal("未注册算法版本应拒绝构造空 meta")
	}
}
