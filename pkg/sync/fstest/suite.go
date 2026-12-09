// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package fstest 提供 `pkg/sync.FS` 的**跨后端一致性套件**。
//
// 为什么需要（2026-12-09 收敛）：ftp / sftp 后端的「写→读→Stat→ListDir→Delete」与
// 「MakeDir→Rename→根列表」两组用例此前**逐字重复**（相似度 0.61–0.80），且断言口径
// 已经分叉 —— ftp 断言「删除后 Stat ⇒ (nil, nil)」，sftp 只断言 err 为 nil（漏掉条目）。
// 同一个 `sync.FS` 契约被两个后端用两种强度验证，回归时必然一处红一处绿。
//
// 用法（新后端接入只需一行）：
//
//	fstest.CoreSuite(t, func(t *testing.T) (sync.FS, func()) {
//		fs := newMyBackendFS(t)
//		return fs, func() { _ = fs.Close() }
//	})
package fstest

import (
	"bytes"
	"context"
	"io"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// Factory 构造一个**空后端**的 FS（根目录为空）。cleanup 可为 nil。
type Factory func(t *testing.T) (fs syncpkg.FS, cleanup func())

// CoreSuite 运行 FS 的最小核心契约：文件往返 + 目录/改名。
//
// 只断言**所有后端都必须满足**的部分；协议特化的行为（大小写、权限位、mtime 精度等）
// 留在各后端自己的用例里。
func CoreSuite(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("WriteReadDelete", func(t *testing.T) { testWriteReadDelete(t, factory) })
	t.Run("MakeDirRename", func(t *testing.T) { testMakeDirRename(t, factory) })
}

func testWriteReadDelete(t *testing.T, factory Factory) {
	t.Helper()
	ctx := context.Background()
	fs, cleanup := factory(t)
	if cleanup != nil {
		defer cleanup()
	}

	// 中文内容：顺手锁「非 ASCII 字节流不经转义/截断」。
	content := []byte("hello fs 中文内容")
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "dir/a.txt",
		bytes.NewReader(content), int64(len(content)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	rc, err := fs.OpenRead(ctx, "dir/a.txt")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("读回内容不一致: %q vs %q", got, content)
	}

	e, serr := fs.Stat(ctx, "dir/a.txt")
	if serr != nil || e == nil {
		t.Fatalf("Stat: %v %v", e, serr)
	}
	if e.Size != int64(len(content)) {
		t.Fatalf("Stat.Size = %d, want %d", e.Size, len(content))
	}
	if e.IsDir {
		t.Fatal("a.txt 不应是目录")
	}

	entries, lerr := fs.ListDir(ctx, "dir")
	if lerr != nil {
		t.Fatalf("ListDir: %v", lerr)
	}
	if len(entries) != 1 || entries[0].Name != "a.txt" {
		t.Fatalf("ListDir = %+v, want 1 个 a.txt", entries)
	}

	if derr := fs.Delete(ctx, "dir/a.txt"); derr != nil {
		t.Fatalf("Delete: %v", derr)
	}
	// 契约（pkg/sync/notexist.go）：缺失必须是 **(nil, nil)** —— 返回 error 的后端
	// 会让上层把「不存在」当成「读失败」，进而 fail-closed 误判损坏。
	if e, serr := fs.Stat(ctx, "dir/a.txt"); serr != nil || e != nil {
		t.Fatalf("删除后 Stat 应 (nil,nil)，got (%v,%v)", e, serr)
	}
}

func testMakeDirRename(t *testing.T, factory Factory) {
	t.Helper()
	ctx := context.Background()
	fs, cleanup := factory(t)
	if cleanup != nil {
		defer cleanup()
	}

	if err := fs.MakeDir(ctx, "sub"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	// 已存在 ⇒ 幂等（各协议的原生 mkdir 都会报错，FS 层负责吞掉）。
	if err := fs.MakeDir(ctx, "sub"); err != nil {
		t.Fatalf("MakeDir 幂等: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "sub/b.txt",
		bytes.NewReader([]byte("b")), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fs.Rename(ctx, "sub/b.txt", "sub/c.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if e, err := fs.Stat(ctx, "sub/c.txt"); err != nil || e == nil {
		t.Fatalf("Rename 后 Stat: %v %v", e, err)
	}
	// 源必须已消失（Rename 不是「复制」）。
	if e, err := fs.Stat(ctx, "sub/b.txt"); err != nil || e != nil {
		t.Fatalf("Rename 后源应消失，(nil,nil)，got (%v,%v)", e, err)
	}

	entries, err := fs.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("ListDir 根: %v", err)
	}
	found := false
	for _, en := range entries {
		if en.IsDir && en.Name == "sub" {
			found = true
		}
	}
	if !found {
		t.Fatalf("根目录应含 sub 目录, got %+v", entries)
	}
}
