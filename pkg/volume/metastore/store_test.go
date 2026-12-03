// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metastore

// store_test.go 钉住 FSStore 的三条语义（2026-12 用户裁定：meta 是业务逻辑、
// volume 层用 FS 原语实现）：
//  1. **原子替换**：写入先落临时名再 Rename 覆盖 ⇒ 读者永远看不到半成品；
//  2. **中间态不可见**：直接放一个 `*.tmp` 文件，Read 仍返回 ErrNotExist；
//  3. **不存在与损坏区分**：缺 meta ⇒ ErrNotExist；超上限 ⇒ 另一类错误。

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func newTestStore(t *testing.T) (*FSStore, string) {
	t.Helper()
	dir := t.TempDir()
	fsys := syncpkg.NewLocalFS(dir, nil)
	return NewFSStore(fsys, "meta"), dir
}

// TestFSStore_WriteReadDelete 基本往返。
func TestFSStore_WriteReadDelete(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	ctx := context.Background()
	rel := "user/dir/a.txt"

	if _, err := s.Read(ctx, rel); !errors.Is(err, ErrNotExist) {
		t.Fatalf("未写入时应 ErrNotExist, got %v", err)
	}
	if err := s.Write(ctx, rel, []byte(`{"size":1}`)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := s.Read(ctx, rel)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(got) != `{"size":1}` {
		t.Fatalf("读回内容 = %q", got)
	}
	if err := s.Delete(ctx, rel); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Read(ctx, rel); !errors.Is(err, ErrNotExist) {
		t.Fatalf("删除后应 ErrNotExist, got %v", err)
	}
	// 再次删除幂等。
	if err := s.Delete(ctx, rel); err != nil {
		t.Fatalf("重复 Delete 应幂等: %v", err)
	}
}

// TestFSStore_OverwriteIsReplacement 覆盖写 = 整份替换（不是追加/合并）。
func TestFSStore_OverwriteIsReplacement(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	ctx := context.Background()
	rel := "user/b.txt"
	if err := s.Write(ctx, rel, []byte(strings.Repeat("A", 100))); err != nil {
		t.Fatalf("Write1: %v", err)
	}
	if err := s.Write(ctx, rel, []byte("B")); err != nil {
		t.Fatalf("Write2: %v", err)
	}
	got, err := s.Read(ctx, rel)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(got) != "B" {
		t.Fatalf("覆盖后内容 = %q, want \"B\"（应是整份替换）", got)
	}
}

// TestFSStore_TmpFilesInvisible 中间态（*.tmp）对读路径不可见。
func TestFSStore_TmpFilesInvisible(t *testing.T) {
	t.Parallel()
	s, dir := newTestStore(t)
	ctx := context.Background()
	rel := "user/c.txt"
	// 模拟"上次写入崩在 Rename 之前"：只留临时文件。
	tmp := filepath.Join(dir, filepath.FromSlash(s.PathFor(rel)+".123.tmp"))
	if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(tmp, []byte("half-written"), 0o644); err != nil {
		t.Fatalf("写 tmp: %v", err)
	}
	if _, err := s.Read(ctx, rel); !errors.Is(err, ErrNotExist) {
		t.Fatalf("只有中间态时应 ErrNotExist（不得读到半成品）, got %v", err)
	}
}

// TestFSStore_Oversize 超上限拒绝（防注入/OOM）。
func TestFSStore_Oversize(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s = s.WithMaxBytes(8)
	ctx := context.Background()
	if err := s.Write(ctx, "user/d.txt", []byte(strings.Repeat("x", 9))); err == nil {
		t.Fatal("超上限写入应报错")
	}
}

// TestFSStore_NilSafety 未装配的 store 必须安全（不 panic）。
func TestFSStore_NilSafety(t *testing.T) {
	t.Parallel()
	var s *FSStore
	ctx := context.Background()
	if _, err := s.Read(ctx, "x"); !errors.Is(err, ErrNotExist) {
		t.Fatalf("nil store Read 应 ErrNotExist, got %v", err)
	}
	if err := s.Write(ctx, "x", []byte("d")); err == nil {
		t.Fatal("nil store Write 应报错")
	}
	if err := s.Delete(ctx, "x"); err != nil {
		t.Fatalf("nil store Delete 应幂等成功, got %v", err)
	}
	if NewFSStore(nil, "meta") != nil {
		t.Fatal("NewFSStore(nil) 应返回 nil")
	}
}

// TestFSStore_PathFor 路径派生：前缀 + rel + .meta，Windows 反斜杠归一。
func TestFSStore_PathFor(t *testing.T) {
	t.Parallel()
	s := NewFSStore(syncpkg.NewLocalFS(t.TempDir(), nil), "meta")
	cases := []struct{ rel, want string }{
		{"user/a.txt", "meta/user/a.txt.meta"},
		{`user\sub\b.bin`, "meta/user/sub/b.bin.meta"},
	}
	for _, tc := range cases {
		if got := s.PathFor(tc.rel); got != tc.want {
			t.Fatalf("PathFor(%q) = %q, want %q", tc.rel, got, tc.want)
		}
	}
}

// recFS 记录写/改名/删除调用序列（用于验证"原子替换"的实现形态）。
type recFS struct {
	syncpkg.FS
	writes  []string
	renames [][2]string
	deletes []string
}

func (r *recFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, path string, rd io.Reader, size, mtime int64) error {
	r.writes = append(r.writes, path)
	return r.FS.WriteFile(ctx, key, path, rd, size, mtime)
}

func (r *recFS) Rename(ctx context.Context, from, to string) error {
	r.renames = append(r.renames, [2]string{from, to})
	return r.FS.Rename(ctx, from, to)
}

func (r *recFS) Delete(ctx context.Context, path string) error {
	r.deletes = append(r.deletes, path)
	return r.FS.Delete(ctx, path)
}

// TestFSStore_WriteUsesTmpThenRename **原子替换的实现形态**：先写临时名（含 .tmp），
// 再 Rename 覆盖正式名，成功路径上不产生 Delete。
//
// 为什么必须锁：若 Write 直接写正式名（跳过 tmp+rename），读者会看到半成品，
// 且崩溃时会留下截断的 meta —— 这是本包存在的理由。
func TestFSStore_WriteUsesTmpThenRename(t *testing.T) {
	t.Parallel()
	rec := &recFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	s := NewFSStore(rec, "meta")
	ctx := context.Background()

	if err := s.Write(ctx, "user/a.txt", []byte("data")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(rec.writes) != 1 {
		t.Fatalf("应恰好 1 次 WriteFile，got %d: %v", len(rec.writes), rec.writes)
	}
	if !strings.HasSuffix(rec.writes[0], ".tmp") {
		t.Fatalf("WriteFile 路径应以 .tmp 结尾（原子替换）, got %q", rec.writes[0])
	}
	if len(rec.renames) != 1 {
		t.Fatalf("应恰好 1 次 Rename，got %d: %v", len(rec.renames), rec.renames)
	}
	if rec.renames[0][0] != rec.writes[0] {
		t.Fatalf("Rename 源应为刚写的临时文件, got %v", rec.renames[0])
	}
	if rec.renames[0][1] != "meta/user/a.txt.meta" {
		t.Fatalf("Rename 目标应为正式路径, got %q", rec.renames[0][1])
	}
	if len(rec.deletes) != 0 {
		t.Fatalf("成功路径不应 Delete，got %v", rec.deletes)
	}
}
