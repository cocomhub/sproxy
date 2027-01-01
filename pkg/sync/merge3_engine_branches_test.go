// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// merge3_engine_branches_test.go 覆盖 syncFileMerge3 的**回退分支**（此前 64.7%，只有一条
// 「无冲突自动合并」的成功用例）：
//   读 base 失败 / 读 base 内容失败 / 读 ours 失败 / 读 ours 内容失败 / 非文本（含 NUL）/
//   写目标失败 —— 全部必须返回 false（交回调用方整文件复制），不得 panic、不得假装成功。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// merge3FS 是 syncFileMerge3 的最小替身：按 path 提供内容或错误，并记录写入结果。
type merge3FS struct {
	bareCapsFS
	files     map[string]string
	openErr   map[string]error
	contentEr map[string]error // 读内容时返回错误
	writeErr  error
	written   map[string]string
}

func (f *merge3FS) OpenRead(_ context.Context, path string) (io.ReadCloser, error) {
	if err := f.openErr[path]; err != nil {
		return nil, err
	}
	if err := f.contentEr[path]; err != nil {
		return io.NopCloser(&mergeErrReader{err: err}), nil
	}
	return io.NopCloser(strings.NewReader(f.files[path])), nil
}

func (f *merge3FS) WriteFile(_ context.Context, _ LogicalKey, path string, r io.Reader, _, _ int64) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	b, _ := io.ReadAll(r)
	if f.written == nil {
		f.written = map[string]string{}
	}
	f.written[path] = string(b)
	return nil
}

// mergeErrReader 立即返回预设错误（模拟读流中途失败）。
type mergeErrReader struct{ err error }

func (r *mergeErrReader) Read([]byte) (int, error) { return 0, r.err }

// newMerge3Transfer 构造被测 fileTransfer（base=旧目标 tmpPath，ours=源 srcPath）。
func newMerge3Transfer(src, dst FS) *fileTransfer {
	var results []FileResult
	ft := &fileTransfer{
		ctx:     context.Background(),
		src:     src,
		dst:     dst,
		srcPath: "a.txt",
		tmpPath: "tmp-a.txt",
		dstPath: "a.txt",
		srcE:    &Entry{Path: "a.txt", MTime: 123, Checksum: "sha"},
		rec:     func(r FileResult) { results = append(results, r) },
	}
	_ = results
	return ft
}

// TestEngine_SyncFileMerge3_FallbackBranches 锁定六条回退分支 + 一条成功路径。
func TestEngine_SyncFileMerge3_FallbackBranches(t *testing.T) {
	t.Parallel()
	e := &Engine{Logger: slog.New(slog.DiscardHandler)}
	ctx := context.Background()

	base := "a\nb\nc\n"
	ours := "a\nB\nc\n"

	okFS := func() (*merge3FS, *merge3FS) {
		src := &merge3FS{files: map[string]string{"a.txt": ours}}
		dst := &merge3FS{files: map[string]string{"tmp-a.txt": base}}
		return src, dst
	}

	// ① 读 base（旧目标）打开失败 ⇒ 回退。
	src, dst := okFS()
	dst.openErr = map[string]error{"tmp-a.txt": errors.New("open base boom")}
	if e.syncFileMerge3(newMerge3Transfer(src, dst)) {
		t.Error("读 base 打开失败应返回 false")
	}
	// ② 读 base 内容失败 ⇒ 回退。
	src, dst = okFS()
	dst.contentEr = map[string]error{"tmp-a.txt": errors.New("read base boom")}
	if e.syncFileMerge3(newMerge3Transfer(src, dst)) {
		t.Error("读 base 内容失败应返回 false")
	}
	// ③ 读 ours（源）打开失败 ⇒ 回退。
	src, dst = okFS()
	src.openErr = map[string]error{"a.txt": errors.New("open ours boom")}
	if e.syncFileMerge3(newMerge3Transfer(src, dst)) {
		t.Error("读 ours 打开失败应返回 false")
	}
	// ④ 读 ours 内容失败 ⇒ 回退。
	src, dst = okFS()
	src.contentEr = map[string]error{"a.txt": errors.New("read ours boom")}
	if e.syncFileMerge3(newMerge3Transfer(src, dst)) {
		t.Error("读 ours 内容失败应返回 false")
	}
	// ⑤ 非文本（含 NUL）⇒ 不合并，回退整文件复制。
	src, dst = okFS()
	src.files["a.txt"] = "a\x00b\n"
	if e.syncFileMerge3(newMerge3Transfer(src, dst)) {
		t.Error("含 NUL 的源不应走三方合并")
	}
	src, dst = okFS()
	dst.files["tmp-a.txt"] = "a\x00b\n"
	if e.syncFileMerge3(newMerge3Transfer(src, dst)) {
		t.Error("含 NUL 的 base 不应走三方合并")
	}
	// ⑥ 写目标失败 ⇒ 回退。
	src, dst = okFS()
	dst.writeErr = errors.New("write boom")
	if e.syncFileMerge3(newMerge3Transfer(src, dst)) {
		t.Error("写目标失败应返回 false")
	}
	// ⑦ 成功路径：合并结果落盘、记录 ActionUpdated（theirs=base ⇒ 不冲突）。
	src, dst = okFS()
	var got []FileResult
	ft := newMerge3Transfer(src, dst)
	ft.rec = func(r FileResult) { got = append(got, r) }
	if !e.syncFileMerge3(ft) {
		t.Fatal("合法文本应走三方合并并返回 true")
	}
	if dst.written["a.txt"] != ours {
		t.Errorf("合并后写入 = %q，want %q", dst.written["a.txt"], ours)
	}
	if len(got) != 1 || got[0].Action != ActionUpdated || got[0].Size != int64(len(ours)) {
		t.Errorf("结果记录不符: %+v", got)
	}
	_ = ctx
}
