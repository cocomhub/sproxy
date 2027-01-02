// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metastore

// store_edges_test.go 补齐本轮发现的未覆盖分支（78.6%）：
//   - `NewFSStoreRaw`（0 覆盖）：`rel` 即完整路径（不追加前缀/`.meta` 后缀），且 nil fs ⇒ nil；
//   - `PathFor` 的 ` "." ` 归一（`path.Clean` 后为根 ⇒ 空前缀段）；
//   - `Write` 的两条失败分支：临时文件写失败 ⇒ 报错；Rename 失败 ⇒ **清理临时文件**
//     （用 WithoutCancel，调用方 ctx 取消也要清）并返回错误。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestNewFSStoreRaw_PathAndRoundTrip 锁定 raw 形态：路径**不**再加前缀与 `.meta` 后缀
// （调用方自带 `meta.MetaPath` 派生约定时，两套约定并存会得到不同路径）。
func TestNewFSStoreRaw_PathAndRoundTrip(t *testing.T) {
	t.Parallel()
	if s := NewFSStoreRaw(nil); s != nil {
		t.Error("nil FS 应返回 nil（调用方按「该卷无 meta」处理）")
	}
	fsys := syncpkg.NewLocalFS(t.TempDir(), nil)
	s := NewFSStoreRaw(fsys)
	ctx := context.Background()

	rel := "meta/docs/a.txt.meta"
	if got := s.PathFor(rel); got != rel {
		t.Fatalf("raw 形态 PathFor 应原样返回（不加前缀/后缀），got %q", got)
	}
	if got := s.PathFor(`meta\docs\b.txt.meta`); got != "meta/docs/b.txt.meta" {
		t.Errorf("raw 形态也应把反斜杠归一为 /，got %q", got)
	}
	if got := s.PathFor("."); got != "" {
		t.Errorf("PathFor(\".\") 应归一为空串，got %q", got)
	}
	// 往返：raw 形态落到 rel 指定的确切路径（不是 meta/meta/...）。
	if err := s.Write(ctx, rel, []byte(`{"size":2}`)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := s.Read(ctx, rel)
	if err != nil || string(got) != `{"size":2}` {
		t.Fatalf("raw 往返失败: %q / %v", got, err)
	}
	// 非 raw 形态的对比：同一 rel 会落到 `<prefix>/<rel>.meta`（两套约定不可混用）。
	plain := NewFSStore(fsys, "meta")
	if got, want := plain.PathFor(rel), "meta/meta/docs/a.txt.meta.meta"; got != want {
		t.Errorf("非 raw 形态 PathFor = %q，want %q", got, want)
	}
}

// TestPathFor_DotNormalization 锁定 `PathFor(".")`/`PathFor("")` 的归一（根 ⇒ 前缀段本身，
// 不产生 `meta/..meta` 这类怪路径）。
func TestPathFor_DotNormalization(t *testing.T) {
	t.Parallel()
	s := NewFSStore(syncpkg.NewLocalFS(t.TempDir(), nil), "meta")
	if got, want := s.PathFor("."), "meta.meta"; got != want {
		t.Errorf("PathFor(\".\") = %q，want %q", got, want)
	}
	if got, want := s.PathFor(""), "meta.meta"; got != want {
		t.Errorf("PathFor(\"\") = %q，want %q", got, want)
	}
}

// failWriteFS 让 WriteFile 恒失败（其余委托真实 LocalFS）。
type failWriteFS struct {
	syncpkg.FS
	err error
}

func (f *failWriteFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return f.err
}

// failRenameFS 让 Rename 恒失败并记录 Delete 调用（验证失败路径清理临时文件）。
type failRenameFS struct {
	syncpkg.FS
	renameErr error
	deleted   []string
}

func (f *failRenameFS) Rename(context.Context, string, string) error { return f.renameErr }

func (f *failRenameFS) Delete(ctx context.Context, p string) error {
	f.deleted = append(f.deleted, p)
	return f.FS.Delete(ctx, p)
}

// ignoreCtxWriteFS 写文件时忽略调用方 ctx（模拟「写已开始，随后 ctx 被取消」的时序）。
type ignoreCtxWriteFS struct{ syncpkg.FS }

func (f *ignoreCtxWriteFS) WriteFile(_ context.Context, key syncpkg.LogicalKey, path string, r io.Reader, size, mtime int64) error {
	return f.FS.WriteFile(context.Background(), key, path, r, size, mtime)
}

// TestWrite_FailureBranches 锁定 Write 的两条失败路径：
//   - 临时文件写失败 ⇒ 报错（不改写正式路径）；
//   - Rename 失败 ⇒ **清理临时文件**（含 ctx 已取消时也清——用 WithoutCancel）并返回错误。
func TestWrite_FailureBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 临时写失败。
	wf := &failWriteFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), err: errors.New("write boom")}
	s := NewFSStore(wf, "meta")
	if err := s.Write(ctx, "user/a.txt", []byte("x")); err == nil || !strings.Contains(err.Error(), "写临时 meta 失败") {
		t.Errorf("临时写失败应报错，got %v", err)
	}

	// ② Rename 失败 ⇒ 清理临时文件，且不留正式文件。
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	rf := &failRenameFS{FS: base, renameErr: errors.New("rename boom")}
	s2 := NewFSStore(rf, "meta")
	if err := s2.Write(ctx, "user/a.txt", []byte("data")); err == nil || !strings.Contains(err.Error(), "提交 meta 失败") {
		t.Fatalf("Rename 失败应报错，got %v", err)
	}
	if len(rf.deleted) != 1 || !strings.HasSuffix(rf.deleted[0], ".tmp") {
		t.Errorf("Rename 失败应清理临时文件，got %v", rf.deleted)
	}
	// 正式路径不得出现（半个文件也不行）。
	if _, rerr := s2.Read(ctx, "user/a.txt"); !errors.Is(rerr, ErrNotExist) {
		t.Errorf("失败后正式路径应不存在，got %v", rerr)
	}

	// ③ ctx 已取消 + 写成功但 Rename 失败 ⇒ 清理必须用 WithoutCancel（否则 Delete
	//    会因同一已取消的 ctx 直接失败，临时文件残留）。
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	rf2 := &failRenameFS{FS: &ignoreCtxWriteFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)},
		renameErr: errors.New("rename boom")}
	s3 := NewFSStore(rf2, "meta")
	if err := s3.Write(canceled, "user/b.txt", []byte("data")); err == nil {
		t.Fatal("Rename 失败应报错")
	}
	if len(rf2.deleted) == 0 {
		t.Error("ctx 已取消时也必须尝试清理临时文件（用 WithoutCancel）")
	}
}

// TestRead_OversizeAndMissing 锁定 Read 的失败态：缺失 ⇒ ErrNotExist（包装）；
// 超上限 ⇒ 另一类错误（与缺失可区分）；nil store ⇒ ErrNotExist。
func TestRead_OversizeAndMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fsys := syncpkg.NewLocalFS(t.TempDir(), nil)
	s := NewFSStore(fsys, "meta").WithMaxBytes(4)

	if _, err := s.Read(ctx, "user/none.txt"); !errors.Is(err, ErrNotExist) {
		t.Errorf("缺失应 ErrNotExist，got %v", err)
	}
	// 超上限：写入直接拒绝。
	if err := s.Write(ctx, "user/big.txt", []byte("1234567890")); err == nil {
		t.Error("超上限写入应被拒绝")
	}
	// 手工放一份超限文件 ⇒ Read 拒绝且错误**不是** ErrNotExist（损坏与缺失可区分）。
	if err := fsys.WriteFile(ctx, syncpkg.LogicalKey{}, s.PathFor("user/big.txt"), bytes.NewReader([]byte("1234567890")), 10, 0); err != nil {
		t.Fatalf("准备超限文件: %v", err)
	}
	if _, err := s.Read(ctx, "user/big.txt"); err == nil || errors.Is(err, ErrNotExist) {
		t.Errorf("超限读取应为另一类错误（非 ErrNotExist），got %v", err)
	}
	// nil store / nil fs。
	var nilStore *FSStore
	if _, err := nilStore.Read(ctx, "x"); !errors.Is(err, ErrNotExist) {
		t.Errorf("nil store Read 应 ErrNotExist，got %v", err)
	}
	if err := nilStore.Write(ctx, "x", []byte("y")); err == nil {
		t.Error("nil store Write 应报错")
	}
	if err := nilStore.Delete(ctx, "x"); err != nil {
		t.Errorf("nil store Delete 应幂等成功，got %v", err)
	}
}
