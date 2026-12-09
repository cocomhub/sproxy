// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLogicalSize_UsesPlaintextSizeCache 钉住 LogicalSize 复用明文大小缓存：
// 缓存命中时即便密文头已损坏也不应重新扫描/返回错误（扫描会因 magic 不匹配失败）。
func TestLogicalSize_UsesPlaintextSizeCache(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root := openTestRoot(t, dir)
	t.Cleanup(func() { _ = root.Close() })
	if err := root.SetEncryption(make([]byte, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	if err := root.MkdirAll("user", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	const rel = "user/cached.bin"
	f, err := root.OpenFileEncrypted(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("OpenFileEncrypted: %v", err)
	}
	if _, werr := f.Write([]byte("0123456789")); werr != nil {
		_ = f.Close()
		t.Fatalf("Write: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	abs := filepath.Join(root.AbsPath(), filepath.FromSlash(rel))
	if _, serr := os.Stat(abs); serr != nil {
		t.Fatalf("Stat: %v", serr)
	}
	// 破坏 magic，但保持文件长度；缓存键按当前 stat 人为写入（命中路径不应读内容）。
	raw, err := os.OpenFile(abs, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if _, werr := raw.WriteAt([]byte("XXXX"), 0); werr != nil {
		_ = raw.Close()
		t.Fatalf("WriteAt: %v", werr)
	}
	_ = raw.Close()
	after, err := os.Stat(abs)
	if err != nil {
		t.Fatalf("Stat after: %v", err)
	}
	root.plainSizeMu.Lock()
	if root.plainSize == nil {
		root.plainSize = make(map[string]plainSizeEntry)
	}
	root.plainSize[rel] = plainSizeEntry{csize: after.Size(), mtime: after.ModTime().UnixNano(), psize: 10}
	root.plainSizeMu.Unlock()

	got, err := root.LogicalSize(rel)
	if err != nil {
		t.Fatalf("缓存命中不应重新扫描损坏密文: %v", err)
	}
	if got != 10 {
		t.Fatalf("LogicalSize=%d, want 10（来自缓存）", got)
	}
}
