// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestPrepareUploadSource_Plain 未启用加密 ⇒ 原路径、清理为 no-op。
func TestPrepareUploadSource_Plain(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(src, []byte("plain"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, cleanup, err := prepareUploadSource(src, false, "")
	if err != nil {
		t.Fatalf("prepareUploadSource: %v", err)
	}
	if got != src {
		t.Fatalf("未加密应返回原路径：%q", got)
	}
	cleanup()
	if _, serr := os.Stat(src); serr != nil {
		t.Fatalf("no-op 清理不应删除源文件：%v", serr)
	}
}

// TestPrepareUploadSource_Encrypt 启用加密 ⇒ 临时文件为密文（带 SPROXY-CIPHER 头）、
// 清理函数删除临时文件、源文件不动。
//
// 真机回归（2026-12-11）：`upload --encrypt --chunked` 此前完全忽略 --encrypt ⇒ 上传明文。
func TestPrepareUploadSource_Encrypt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	plain := []byte("secret-payload")
	if err := os.WriteFile(src, plain, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, cleanup, err := prepareUploadSource(src, true, e2eeTestKeyHex)
	if err != nil {
		t.Fatalf("prepareUploadSource: %v", err)
	}
	if got == src {
		t.Fatal("加密时必须使用临时文件，不能原地改源")
	}
	data, rerr := os.ReadFile(got)
	if rerr != nil {
		t.Fatalf("读临时文件: %v", rerr)
	}
	if bytes.Equal(data, plain) {
		t.Fatal("临时文件不应是明文")
	}
	if !bytes.HasPrefix(data, []byte("SPROXY-CIPHER-v1")) {
		t.Fatalf("临时文件应带密文头：%q", data[:min(20, len(data))])
	}
	cleanup()
	if _, serr := os.Stat(got); !os.IsNotExist(serr) {
		t.Fatalf("清理后临时文件应删除：%v", serr)
	}
	if srcData, _ := os.ReadFile(src); !bytes.Equal(srcData, plain) {
		t.Fatal("源文件必须保持不变")
	}
	// 非法 key ⇒ 报错（不产生临时文件）。
	if _, _, kerr := prepareUploadSource(src, true, "bad"); kerr == nil {
		t.Fatal("非法 key 应报错")
	}
}
