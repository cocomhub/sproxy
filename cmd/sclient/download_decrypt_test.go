// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDownloadDecryptor_Parse 锁定 `--decrypt` 的 fail-fast 语义：
// 未启用 ⇒ no-op；启用但 key 非法 ⇒ **构造期**报错（不等下载完才失败）。
func TestDownloadDecryptor_Parse(t *testing.T) {
	t.Parallel()
	d, err := newDownloadDecryptor(false, "")
	if err != nil || d.enabled {
		t.Fatalf("未启用应返回 no-op：%+v %v", d, err)
	}
	if _, err := newDownloadDecryptor(true, "not-hex"); err == nil {
		t.Fatal("非法 key 应在构造期报错")
	}
	if _, err := newDownloadDecryptor(true, e2eeTestKeyHex); err != nil {
		t.Fatalf("合法 key 应通过：%v", err)
	}
}

// TestDownloadOneTarget_Decrypts 锁定**并发路径也解密**（真机 2026-12-11：`-r/--manifest --decrypt`
// 此前静默忽略 flag，用户拿到密文）。
func TestDownloadOneTarget_Decrypts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := filepath.Join(dir, "f.bin")
	plain := []byte("e2ee-plain-content")
	key, err := e2eeKeyFromHex(e2eeTestKeyHex)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	// 预置**密文**，fake downloader 原样保留（模拟服务端返回密文）。
	cipherText := mustEncryptForTest(t, plain, key)
	if werr := os.WriteFile(local, cipherText, 0o644); werr != nil {
		t.Fatalf("写密文: %v", werr)
	}
	f := &cipherPreservingDownloader{}
	dec, derr := newDownloadDecryptor(true, e2eeTestKeyHex)
	if derr != nil {
		t.Fatalf("decryptor: %v", derr)
	}
	if err := downloadOneTarget(context.Background(), f, localTarget{remote: "r", local: local}, false, dec); err != nil {
		t.Fatalf("downloadOneTarget: %v", err)
	}
	got, rerr := os.ReadFile(local)
	if rerr != nil {
		t.Fatalf("读回: %v", rerr)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("并发路径必须解密：got %q, want %q", got, plain)
	}
}

// e2eeTestKeyHex 是 32B 全零测试密钥（64 hex）。
const e2eeTestKeyHex = "0000000000000000000000000000000000000000000000000000000000000000"

// cipherPreservingDownloader 保留目标文件原内容（模拟「服务端给的是密文」）。
type cipherPreservingDownloader struct{ manifestFakeDownloader }

func (c *cipherPreservingDownloader) DownloadResumable(_ context.Context, _, _ string) error {
	return nil
}

// mustEncryptForTest 用生产加密实现生成密文（避免手写 AES 细节）。
func mustEncryptForTest(t *testing.T, plain, key []byte) []byte {
	t.Helper()
	src := filepath.Join(t.TempDir(), "plain.bin")
	if err := os.WriteFile(src, plain, 0o644); err != nil {
		t.Fatalf("写明文: %v", err)
	}
	out := filepath.Join(t.TempDir(), "cipher.enc")
	if err := encryptToFile(src, key, out); err != nil {
		t.Fatalf("encryptToFile: %v", err)
	}
	b, rerr := os.ReadFile(out)
	if rerr != nil {
		t.Fatalf("读密文: %v", rerr)
	}
	return b
}

// TestDownloadDecryptor_RejectsNonCipher 锁定易用性（2026-12-11）：目标不是 E2EE 密文时给出
// **可诊断**错误（重复 --decrypt / 非加密文件），而不是底层解密失败。
func TestDownloadDecryptor_RejectsNonCipher(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.txt")
	if err := os.WriteFile(plain, []byte("already-plain"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	dec, err := newDownloadDecryptor(true, e2eeTestKeyHex)
	if err != nil {
		t.Fatalf("decryptor: %v", err)
	}
	derr := dec.apply(plain)
	if derr == nil || !strings.Contains(derr.Error(), "不是 E2EE 密文") {
		t.Fatalf("非密文应给出可诊断错误：%v", derr)
	}
	if !strings.Contains(derr.Error(), "--decrypt") {
		t.Fatalf("错误信息应指路去掉 --decrypt：%v", derr)
	}
	// 文件不存在 ⇒ 明确报错（不静默成功）。
	if derr := dec.apply(filepath.Join(dir, "nope")); derr == nil {
		t.Fatal("文件不存在应报错")
	}
}

// TestTotalChunksFor 锁定分块数计算（纯函数；此前用远端 Stat 取大小）。
func TestTotalChunksFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		size, chunk int64
		want        int
	}{
		{0, 4 << 20, 0},
		{1, 4 << 20, 1},
		{4 << 20, 4 << 20, 1},
		{(4 << 20) + 1, 4 << 20, 2},
		{100, 0, 0},
	}
	for _, c := range cases {
		if got := totalChunksFor(c.size, c.chunk); got != c.want {
			t.Fatalf("totalChunksFor(%d,%d)=%d, want %d", c.size, c.chunk, got, c.want)
		}
	}
}
