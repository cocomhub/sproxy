// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// local_fs_block_test.go 覆盖 LocalFS 的**同卷移动/复制/硬链接**与**块级随机读写**能力
// （Move/Copy/Link/WriteAt 此前 0 覆盖）：它们是 sync.Mover/Copier/Linker 与
// BlockAccessor 的实现面，错了会让差量同步/块级修复写到错位置或悄悄退化成全量重传。

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalFS_MoveCopyLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := NewLocalFS(t.TempDir(), nil)

	// 准备源文件。
	if err := l.WriteFile(ctx, LogicalKey{}, "a.txt", strReader("hello"), 5, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Move = Rename（源移除、目标在位）。
	if err := l.Move(ctx, "a.txt", "moved.txt"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if e, _ := l.Stat(ctx, "a.txt"); e != nil {
		t.Fatal("Move 后源应不存在")
	}
	if e, _ := l.Stat(ctx, "moved.txt"); e == nil || e.Size != 5 {
		t.Fatalf("Move 后目标应存在且保留大小: %+v", e)
	}

	// Copy（源保留、目标新写）。
	if err := l.Copy(ctx, "moved.txt", "copied.txt"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	rc, oerr := l.OpenRead(ctx, "copied.txt")
	if oerr != nil {
		t.Fatalf("OpenRead copied: %v", oerr)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "hello" {
		t.Fatalf("Copy 内容 = %q，want hello", body)
	}
	if e, _ := l.Stat(ctx, "moved.txt"); e == nil {
		t.Fatal("Copy 后源必须保留")
	}

	// Link（硬链接：两名字共享内容）。
	if err := l.Link(ctx, "copied.txt", "linked.txt"); err != nil {
		t.Fatalf("Link: %v", err)
	}
	rc2, lerr := l.OpenRead(ctx, "linked.txt")
	if lerr != nil {
		t.Fatalf("OpenRead linked: %v", lerr)
	}
	body2, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if string(body2) != "hello" {
		t.Fatalf("Link 目标内容 = %q", body2)
	}
}

// TestLocalFS_MoveCopyLink_CtxAndArgs：三条入口都必须先响应 ctx 取消与非法路径（fail-closed，
// 不得先动磁盘再校验）。
func TestLocalFS_MoveCopyLink_CtxAndArgs(t *testing.T) {
	t.Parallel()
	l := NewLocalFS(t.TempDir(), nil)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	if err := l.Copy(canceled, "a", "b"); err == nil {
		t.Error("Copy 应响应 ctx 取消")
	}
	if err := l.Link(canceled, "a", "b"); err == nil {
		t.Error("Link 应响应 ctx 取消")
	}
	if err := l.Link(context.Background(), "../escape", "b"); err == nil {
		t.Error("Link 源路径穿越必须拒绝")
	}
	if err := l.Link(context.Background(), "a", "../escape"); err == nil {
		t.Error("Link 目标路径穿越必须拒绝")
	}
	// Copy 源不存在 ⇒ 报错（不得静默成功造空文件）。
	if err := l.Copy(context.Background(), "missing.txt", "dst.txt"); err == nil {
		t.Error("Copy 源不存在必须报错")
	}
	// Copy 源存在但 Stat 失败路径不可达时也必须报错（Stat 缺失分支）——借 Link 造出
	// 「OpenRead 能读但 Stat 取不到」的形态不便构造，此处至少锁住「源不存在不得造目标」。
	if e, _ := l.Stat(context.Background(), "dst.txt"); e != nil {
		t.Fatalf("Copy 失败后不得留下目标: %+v", e)
	}
}

// TestLocalFS_BlockAccessor 锁定 BlockAccessor 的随机读写：
// OpenWriterAt 预分配 size（Truncate）+ Close 保留 mtime；WriteAt 按偏移写入；
// OpenReaderAt 读回同内容；ctx 取消与非法路径拒绝。
func TestLocalFS_BlockAccessor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	l := NewLocalFS(root, nil)

	mtime := time.Now().Add(-2 * time.Hour).UnixNano()
	w, closer, err := l.OpenWriterAt(ctx, "sub/block.bin", 8, mtime)
	if err != nil {
		t.Fatalf("OpenWriterAt: %v", err)
	}
	if _, werr := w.WriteAt([]byte("ABCD"), 0); werr != nil {
		t.Fatalf("WriteAt: %v", werr)
	}
	if _, werr := w.WriteAt([]byte("EFGH"), 4); werr != nil {
		t.Fatalf("WriteAt 2: %v", werr)
	}
	if cerr := closer.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	// Close 后应保留传入的 mtime（与 WriteFile 同语义）。
	fi, serr := os.Stat(filepath.Join(root, "sub", "block.bin"))
	if serr != nil {
		t.Fatalf("Stat: %v", serr)
	}
	if got := fi.ModTime().UnixNano(); got != mtime {
		t.Errorf("mtime 未保留: got %d want %d", got, mtime)
	}

	r, rcloser, err := l.OpenReaderAt(ctx, "sub/block.bin")
	if err != nil {
		t.Fatalf("OpenReaderAt: %v", err)
	}
	buf := make([]byte, 4)
	if _, rerr := r.ReadAt(buf, 4); rerr != nil && rerr != io.EOF {
		t.Fatalf("ReadAt: %v", rerr)
	}
	if string(buf) != "EFGH" {
		t.Fatalf("ReadAt offset 4 = %q，want EFGH", buf)
	}
	if cerr := rcloser.Close(); cerr != nil {
		t.Fatalf("Reader Close: %v", cerr)
	}

	// 取消 ctx / 非法路径 ⇒ 拒绝（不得打开文件）。
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, cerr := l.OpenReaderAt(canceled, "sub/block.bin"); cerr == nil {
		t.Error("OpenReaderAt 应响应 ctx 取消")
	}
	if _, _, cerr := l.OpenWriterAt(canceled, "x", 0, 0); cerr == nil {
		t.Error("OpenWriterAt 应响应 ctx 取消")
	}
	if _, _, cerr := l.OpenReaderAt(ctx, "../escape"); cerr == nil {
		t.Error("OpenReaderAt 应拒绝穿越路径")
	}
	if _, _, cerr := l.OpenWriterAt(ctx, "../escape", 0, 0); cerr == nil {
		t.Error("OpenWriterAt 应拒绝穿越路径")
	}
	// mtime == 0 ⇒ 不调 Chtimes、正常 Close。
	w2, c2, err := l.OpenWriterAt(ctx, "plain.bin", 0, 0)
	if err != nil {
		t.Fatalf("OpenWriterAt(mtime=0): %v", err)
	}
	if _, werr := w2.WriteAt([]byte("z"), 0); werr != nil {
		t.Fatalf("WriteAt(plain): %v", werr)
	}
	if cerr := c2.Close(); cerr != nil {
		t.Fatalf("Close(plain): %v", cerr)
	}
}

// strReader 把字符串包成 io.Reader（小工具，避免每处 strings.NewReader 重复 import）。
func strReader(s string) io.Reader { return &stringReader{s: s} }

type stringReader struct{ s string }

func (r *stringReader) Read(p []byte) (int, error) {
	if r.s == "" {
		return 0, io.EOF
	}
	n := copy(p, r.s)
	r.s = r.s[n:]
	return n, nil
}
