// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestEncryptedCachePath_ContentFingerprint 锁定加密缓存的**内容指纹**：
// 同 size、同 mtime 但**内容不同**的源文件不得命中同一缓存（否则上传旧密文 = 错误内容）。
//
// 真机风险场景：`rsync -t` / 恢复备份 / 复制粘贴保留时间戳。
func TestEncryptedCachePath_ContentFingerprint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	// 大于 128KiB ⇒ 走「首尾采样」分支。
	body := make([]byte, 200<<10)
	for i := range body {
		body[i] = byte(i)
	}
	if err := os.WriteFile(src, body, 0o644); err != nil {
		t.Fatal(err)
	}
	fixed := time.Unix(1700000000, 0)
	if err := os.Chtimes(src, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	p1, err := encryptedCachePath(src)
	if err != nil {
		t.Fatalf("path1: %v", err)
	}
	// 内容不变（同 size、同 mtime）⇒ 路径稳定（续传可复用）。
	p2, err := encryptedCachePath(src)
	if err != nil {
		t.Fatalf("path2: %v", err)
	}
	if p1 != p2 {
		t.Fatalf("内容不变时路径应稳定：%s vs %s", p1, p2)
	}
	// 改**首部**一个字节（保持 size 与 mtime）⇒ 路径必须变化。
	mut := append([]byte(nil), body...)
	mut[0] ^= 0xff
	if werr := os.WriteFile(src, mut, 0o644); werr != nil {
		t.Fatal(werr)
	}
	if terr := os.Chtimes(src, fixed, fixed); terr != nil {
		t.Fatal(terr)
	}
	p3, err := encryptedCachePath(src)
	if err != nil {
		t.Fatalf("path3: %v", err)
	}
	if p3 == p1 {
		t.Fatal("内容变化但 mtime/size 未变 ⇒ 缓存路径必须变化（否则上传旧密文）")
	}
	// 改**尾部**一个字节 ⇒ 同样必须变化。
	mut2 := append([]byte(nil), body...)
	mut2[len(mut2)-1] ^= 0xff
	if werr := os.WriteFile(src, mut2, 0o644); werr != nil {
		t.Fatal(werr)
	}
	if terr := os.Chtimes(src, fixed, fixed); terr != nil {
		t.Fatal(terr)
	}
	p4, err := encryptedCachePath(src)
	if err != nil {
		t.Fatalf("path4: %v", err)
	}
	if p4 == p1 {
		t.Fatal("尾部内容变化也必须换缓存路径")
	}
}
