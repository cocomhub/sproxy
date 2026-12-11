// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPrepareUploadSource_Plain 未启用加密 ⇒ 原路径、清理为 no-op。
func TestPrepareUploadSource_Plain(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(src, []byte("plain"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, _, cleanup, err := prepareUploadSource(src, false, "", true)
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
	got, _, cleanup, err := prepareUploadSource(src, true, e2eeTestKeyHex, false)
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
	if _, _, _, kerr := prepareUploadSource(src, true, "bad", false); kerr == nil {
		t.Fatal("非法 key 应报错")
	}
}

// TestPrepareUploadSource_CacheReuse 锁定加密缓存的**确定性复用**（2026-12-11）：
// 同一源文件重复准备 ⇒ 返回同一密文路径且**不重新加密**（否则续传永远对不上，每次从零重传）。
func TestPrepareUploadSource_CacheReuse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(src, bytes.Repeat([]byte("x"), 4096), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	p1, _, cleanup1, err := prepareUploadSource(src, true, e2eeTestKeyHex, true)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	defer cleanup1()
	if !strings.HasPrefix(p1, filepath.Join(os.TempDir(), "sproxy-client", "e2ee")) {
		t.Fatalf("缓存应落在 tempclean 覆盖的目录：%s", p1)
	}
	st1, serr := os.Stat(p1)
	if serr != nil {
		t.Fatalf("stat: %v", serr)
	}
	// 第二次（续传/重跑）⇒ 同一路径，且文件 mtime 不变（未重新加密）。
	p2, _, cleanup2, err := prepareUploadSource(src, true, e2eeTestKeyHex, true)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	defer cleanup2()
	if p1 != p2 {
		t.Fatalf("同源应复用同一缓存：%s vs %s", p1, p2)
	}
	st2, _ := os.Stat(p2)
	if !st2.ModTime().Equal(st1.ModTime()) {
		t.Fatalf("复用时不应重新加密（mtime 变了）")
	}

	// keepCache=false ⇒ 清理删除缓存。
	p3, _, cleanup3, err := prepareUploadSource(src, true, e2eeTestKeyHex, false)
	if err != nil {
		t.Fatalf("third: %v", err)
	}
	cleanup3()
	if _, serr := os.Stat(p3); !os.IsNotExist(serr) {
		t.Fatalf("keepCache=false 应删除缓存：%v", serr)
	}
}

// TestPrepareUploadSource_SourceChangeInvalidates 锁定「源改动 ⇒ 新缓存名 + 旧版本被清」。
func TestPrepareUploadSource_SourceChangeInvalidates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "b.bin")
	if err := os.WriteFile(src, []byte("v1"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	p1, _, c1, err := prepareUploadSource(src, true, e2eeTestKeyHex, true)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	defer c1()
	// 改内容并显式推进 mtime（size 也变 ⇒ 名字必变）。
	if werr := os.WriteFile(src, []byte("v2-longer"), 0o644); werr != nil {
		t.Fatalf("rewrite: %v", werr)
	}
	p2, _, c2, err := prepareUploadSource(src, true, e2eeTestKeyHex, true)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	defer c2()
	if p1 == p2 {
		t.Fatal("源改动后应换用新缓存名")
	}
	if _, serr := os.Stat(p1); !os.IsNotExist(serr) {
		t.Fatalf("旧版本缓存应被清理：%v", serr)
	}
}

// TestPrepareUploadSource_ReturnsSourceMTime 锁定加密上传的 **源 mtime**：
// 加密后上传的是临时密文文件（mtime = 加密时刻）⇒ 必须把源文件 mtime 显式带给服务端，
// 否则 meta 记录的 mtime 变成"刚刚"（真机 2026-12-11 复现）。
func TestPrepareUploadSource_ReturnsSourceMTime(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "m.bin")
	if err := os.WriteFile(src, []byte("mtime-src"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	want := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(src, want, want); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	got, mtime, cleanup, err := prepareUploadSource(src, true, e2eeTestKeyHex, false)
	if err != nil {
		t.Fatalf("prepareUploadSource: %v", err)
	}
	defer cleanup()
	if got == src {
		t.Fatal("应返回加密缓存路径")
	}
	if mtime != want.UnixNano() {
		t.Fatalf("源 mtime = %d，期望 %d", mtime, want.UnixNano())
	}
	// 未加密路径不需要覆盖 mtime（返回 0 = 用文件自身）。
	if _, m0, _, err := prepareUploadSource(src, false, "", false); err != nil || m0 != 0 {
		t.Fatalf("未加密应返回 mtime=0：%d %v", m0, err)
	}
}
