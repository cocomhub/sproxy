// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// capability_small_gaps_test.go 补 pkg/sync 的若干 0% 小件：
//
//   - `EncryptedFS` 剩余转发（`ListDir`/`Stat`/`Rename`/`ListDirNames`）与写路径错误
//     （非法 key / 读源中途失败 —— io.Pipe 错误传播不得死锁）；
//   - `BlobResolveError` 的 `Error`/`Unwrap` 与 `AssertBlobToLogical`；
//   - `readerAtLen` 的**无 Seek 探测路径**（`readerAtLenProbe`/`readerAtReadable`）与
//     `readerAtLenSeeker` 的各 Seek 失败分支；
//   - `Engine.deleteDstPathOf`（删除传播错误条目的目标路径换算）。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"testing"
)

// recEncInner 记录调用的最小 FS（用于 EncryptedFS 转发断言）。
type recEncInner struct {
	calls []string
	err   error
}

func (r *recEncInner) note(s string) error {
	r.calls = append(r.calls, s)
	return r.err
}

func (r *recEncInner) ListDir(context.Context, string) ([]Entry, error) {
	return nil, r.note("ListDir")
}
func (r *recEncInner) Stat(context.Context, string) (*Entry, error) {
	return &Entry{Name: "x", Size: 3}, r.note("Stat")
}
func (r *recEncInner) OpenRead(context.Context, string) (io.ReadCloser, error) {
	if err := r.note("OpenRead"); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(nil)), nil
}
func (r *recEncInner) WriteFile(context.Context, LogicalKey, string, io.Reader, int64, int64) error {
	return r.note("WriteFile")
}
func (r *recEncInner) Rename(context.Context, string, string) error { return r.note("Rename") }
func (r *recEncInner) Delete(context.Context, string) error         { return r.note("Delete") }
func (r *recEncInner) MakeDir(context.Context, string) error        { return r.note("MakeDir") }

func (r *recEncInner) has(name string) bool {
	return slices.Contains(r.calls, name)
}

// nameListerOnly 额外实现 NameLister（同时保留核心 FS）。
type nameListerOnly struct {
	*recEncInner
	gotPath string
}

func (n *nameListerOnly) ListDirNames(_ context.Context, p string) ([]Entry, error) {
	n.gotPath = p
	return []Entry{{Name: "n.txt", Size: 1}}, nil
}

// TestEncryptedFS_RemainingForwards：ListDir/Stat/Rename 转发与 ListDirNames（有/无能力）。
func TestEncryptedFS_RemainingForwards(t *testing.T) {
	t.Parallel()
	key := make([]byte, 32)
	ctx := context.Background()

	// 核心转发：ListDir/Stat/Rename/Delete/MakeDir。
	rec := &recEncInner{}
	efs := NewEncryptedFS(rec, key)
	if _, err := efs.ListDir(ctx, "d"); err != nil || !rec.has("ListDir") {
		t.Fatalf("ListDir 应转发: err=%v calls=%v", err, rec.calls)
	}
	if e, err := efs.Stat(ctx, "a"); err != nil || e == nil || !rec.has("Stat") {
		t.Fatalf("Stat 应转发: e=%+v err=%v", e, err)
	}
	if err := efs.Rename(ctx, "a", "b"); err != nil || !rec.has("Rename") {
		t.Fatalf("Rename 应转发: err=%v", err)
	}

	// ListDirNames：内层无 NameLister ⇒ 回落 ListDir。
	rec2 := &recEncInner{}
	efs2 := NewEncryptedFS(rec2, key)
	if _, err := efs2.ListDirNames(ctx, "d"); err != nil {
		t.Fatalf("ListDirNames 回落 ListDir: %v", err)
	}
	if !rec2.has("ListDir") {
		t.Fatalf("回落路径应调用内层 ListDir: %v", rec2.calls)
	}

	// ListDirNames：内层实现 NameLister ⇒ 委托并透传路径。
	nl := &nameListerOnly{recEncInner: &recEncInner{}}
	efs3 := NewEncryptedFS(nl, key)
	got, err := efs3.ListDirNames(ctx, "p/")
	if err != nil || len(got) != 1 || got[0].Name != "n.txt" || nl.gotPath != "p/" {
		t.Fatalf("ListDirNames 应委托 NameLister: got=%+v path=%q err=%v", got, nl.gotPath, err)
	}
}

// errReader 在第一次读取后返回错误（驱动加密写的中途失败）。
type errReader struct{ n int }

func (r *errReader) Read(p []byte) (int, error) {
	if r.n > 0 {
		return 0, errors.New("读源失败")
	}
	r.n++
	copy(p, "partial")
	return 7, nil
}

// TestEncryptedFS_WriteFileErrorPaths：非法 key / 读源失败 —— 错误传播且不死锁。
func TestEncryptedFS_WriteFileErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 非法 key（非 32 字节）⇒ 构造加密 writer 失败 ⇒ 错误传播。
	bad := NewEncryptedFS(&recEncInner{}, []byte("short"))
	if err := bad.WriteFile(ctx, LogicalKey{}, "a.bin", bytes.NewReader([]byte("hi")), 2, 0); err == nil {
		t.Fatal("非法 key 应报错（不得静默落明文）")
	}

	// ② 读源中途失败 ⇒ 错误传播（pipe 以错误关闭，内层读失败）。
	m := &memFSEnc{files: map[string][]byte{}, dirs: map[string]bool{}}
	good := NewEncryptedFS(m, make([]byte, 32))
	if err := good.WriteFile(ctx, LogicalKey{}, "b.bin", &errReader{}, 7, 0); err == nil {
		t.Fatal("读源失败应报错")
	}

	// ③ OpenRead 底层不存在 ⇒ 错误透传。
	if _, err := good.OpenRead(ctx, "missing.bin"); err == nil {
		t.Fatal("底层缺失应报错")
	}
}

// TestBlobResolveErrorAndAssert：Error/Unwrap 文案与能力断言。
func TestBlobResolveErrorAndAssert(t *testing.T) {
	t.Parallel()

	var nilErr *BlobResolveError
	if got := nilErr.Error(); got != ErrBlobUnresolved.Error() {
		t.Fatalf("nil 接收者 Error 应回落哨兵文案: %q", got)
	}
	empty := &BlobResolveError{}
	if got := empty.Error(); got != ErrBlobUnresolved.Error() {
		t.Fatalf("空 Reason 应回落哨兵文案: %q", got)
	}
	withReason := &BlobResolveError{Reason: "ambiguous"}
	if got := withReason.Error(); got != ErrBlobUnresolved.Error()+": ambiguous" {
		t.Fatalf("带 Reason 文案不符: %q", got)
	}
	if withReason.Unwrap() != ErrBlobUnresolved {
		t.Fatal("Unwrap 应返回 ErrBlobUnresolved")
	}
	if !errors.Is(withReason, ErrBlobUnresolved) {
		t.Fatal("errors.Is 应匹配 ErrBlobUnresolved")
	}

	// AssertBlobToLogical：未实现 ⇒ nil；实现 ⇒ 返回自身。
	if got := AssertBlobToLogical(&recEncInner{}); got != nil {
		t.Fatalf("未实现 BlobToLogicalResolver 应返回 nil，got %v", got)
	}
	res := &blobResolverStub{}
	if got := AssertBlobToLogical(res); got != res {
		t.Fatal("实现 BlobToLogicalResolver 应返回该实例")
	}
}

type blobResolverStub struct{ recEncInner }

func (b *blobResolverStub) ResolveBlob(context.Context, string) (BlobMapping, error) {
	return BlobMapping{}, nil
}

// readerAtOnly 只暴露 io.ReaderAt（无 Seeker/Len）——驱动指数探测 + 二分路径。
type readerAtOnly struct {
	data []byte
	err  error
}

func (r *readerAtOnly) ReadAt(p []byte, off int64) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	n := copy(p, r.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// failingSeeker 可控在指定 Seek 调用返回错误。
type failingSeeker struct {
	calls int
	fail  int // 第几次（1-based）Seek 返回错误；0 = 不失败
}

func (s *failingSeeker) ReadAt(p []byte, off int64) (int, error) { return 0, io.EOF }
func (s *failingSeeker) Seek(offset int64, whence int) (int64, error) {
	s.calls++
	if s.fail != 0 && s.calls == s.fail {
		return 0, errors.New("seek 失败")
	}
	switch whence {
	case io.SeekCurrent:
		return 0, nil
	case io.SeekEnd:
		return 9, nil
	default:
		return 0, nil
	}
}

// TestReaderAtLenBranches：无 Seek 探测（含 0 字节/精确幂边界）、探测错误、Seek 各失败分支。
func TestReaderAtLenBranches(t *testing.T) {
	t.Parallel()

	// nil ⇒ (0,nil)。
	if n, err := readerAtLen(nil); n != 0 || err != nil {
		t.Fatalf("readerAtLen(nil) = %d,%v", n, err)
	}

	// 无 Seek 的 ReaderAt：长度探测（含 0 / 1 / 5 / 300 跨指数边界）。
	for _, size := range []int{0, 1, 5, 300} {
		data := bytes.Repeat([]byte("a"), size)
		n, err := readerAtLen(&readerAtOnly{data: data})
		if err != nil || n != int64(size) {
			t.Fatalf("readerAtLenProbe(%d) = %d,%v", size, n, err)
		}
	}

	// 空输入（0 字节）经探测路径不得多算 1 字节（旧实现以 hi=1 起步 ⇒ 返回 1）：
	// BlockDiff 空源 vs 空目标必须无差异。
	if diffs, derr := BlockDiff(&readerAtOnly{}, &readerAtOnly{}, 1024); derr != nil || len(diffs) != 0 {
		t.Fatalf("空 ReaderAt 源 BlockDiff 应无差异: len=%d err=%v", len(diffs), derr)
	}

	// 探测遇到非 EOF 错误 ⇒ 原样返回。
	boom := errors.New("盘读失败")
	if _, err := readerAtLen(&readerAtOnly{err: boom}); !errors.Is(err, boom) {
		t.Fatalf("ReaderAt 真错误应上抛，got %v", err)
	}

	// 有 Seek：正常返回尾部偏移。
	if n, err := readerAtLen(bytes.NewReader([]byte("abcdef"))); n != 6 || err != nil {
		t.Fatalf("Seeker 快路径 = %d,%v", n, err)
	}
	// Seek 三次调用中任一次失败 ⇒ 错误返回。
	for _, failAt := range []int{1, 2, 3} {
		if _, err := readerAtLenSeeker(&failingSeeker{fail: failAt}); err == nil {
			t.Fatalf("第 %d 次 Seek 失败应返回错误", failAt)
		}
	}
	// 全成功 ⇒ 返回尾部偏移（9）。
	if n, err := readerAtLenSeeker(&failingSeeker{}); n != 9 || err != nil {
		t.Fatalf("Seeker 全成功应返回尾部偏移 9，got %d,%v", n, err)
	}
}

// TestEngine_DeleteDstPathOf：删除传播错误条目的目标路径换算（去目标前缀后拼回 job.Dst）。
func TestEngine_DeleteDstPathOf(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	job := &Job{Dst: "dst"}
	d := &DiffEntry{Path: "dst/sub/a.txt"}
	if got := e.deleteDstPathOf(job, d); got != "dst/sub/a.txt" {
		t.Fatalf("deleteDstPathOf = %q，want dst/sub/a.txt", got)
	}
	// 目标根为空：直接取原路径。
	jobEmpty := &Job{Dst: ""}
	d2 := &DiffEntry{Path: "b.txt"}
	if got := e.deleteDstPathOf(jobEmpty, d2); got != "b.txt" {
		t.Fatalf("空 Dst 时 deleteDstPathOf = %q，want b.txt", got)
	}
}
