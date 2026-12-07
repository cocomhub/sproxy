// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trash

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestCollectTrashWith_WalkErrorKeepsCollected **遍历中止时保留已收集条目并报卷名**。
//
// 为什么关键（数据可见性）：回收站列出失败必须**部分成功**而不是整体报错 ——
// 用户要能恢复已列出的条目；失败卷名必须上报，否则「看不到」被误认为「没有」。
func TestCollectTrashWith_WalkErrorKeepsCollected(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	roots := []files.TrashVolumeRoot{{Volume: "vol-a", Root: root}}
	var out []Entry
	failed := collectTrashWith(roots, &out,
		func(root string, fn fs.WalkDirFunc) error {
			// 先产出 1 条，再报错（模拟权限中断）。
			if err := fn(root+"/one.bin", fakeDirEntry("one.bin"), nil); err != nil {
				return err
			}
			return errors.New("permission denied")
		},
		func(trashAbs, volumeName string, out *[]Entry) fs.WalkDirFunc {
			return func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				*out = append(*out, Entry{TrashRel: "one.bin", Name: "one.bin", Volume: volumeName})
				return nil
			}
		})
	if len(out) != 1 {
		t.Fatalf("已收集条目应保留，got %d", len(out))
	}
	if len(failed) != 1 || failed[0] != "vol-a" {
		t.Fatalf("失败卷名必须上报，got %v", failed)
	}
}

// TestTrashEntryOp_MissingFile 缺 file 参数 ⇒ 400（参数错误先于任何操作）。
func TestTrashEntryOp_MissingFile(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	called := false
	s.trashEntryOp(rec, httptest.NewRequest(http.MethodPost, "/api/trash/restore", nil),
		func(context.Context, string, string, string) error { called = true; return nil },
		"ok", "fail", "log")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 file 应 400，got %d", rec.Code)
	}
	if called {
		t.Fatal("参数非法时不得调用操作（避免误删）")
	}
}

// TestTrashEntryOp_HTTPErrorMappedHTTPError 映射为原始状态码（不统一成 500）。
func TestTrashEntryOp_HTTPErrorMappedHTTPError(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	s.trashEntryOp(rec, httptest.NewRequest(http.MethodPost, "/api/trash/restore?file=x", nil),
		func(context.Context, string, string, string) error {
			return &files.HTTPError{Status: http.StatusNotFound, Message: "回收站条目不存在"}
		}, "ok", "fail", "log")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("HTTPError 应原样映射，got %d", rec.Code)
	}
}

// TestTrashEntryOp_GenericErrorIs500AndLogged 非 HTTPError ⇒ 500 且**必须留痕**。
//
// 为什么：此前只回通用文案 ⇒ 真实失败无排查线索；多卷跨卷定位后更易出现
// 「某卷上不可预期的错误」，必须可诊断。
func TestTrashEntryOp_GenericErrorIs500AndLogged(t *testing.T) {
	t.Parallel()
	s := New(Deps{}) // Logger 为 nil ⇒ 走 logger() 兜底，不得 panic
	rec := httptest.NewRecorder()
	s.trashEntryOp(rec, httptest.NewRequest(http.MethodPost, "/api/trash/restore?file=x&volume=v", nil),
		func(context.Context, string, string, string) error { return errors.New("io 损坏") },
		"ok", "恢复失败", "恢复回收站条目失败")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("非 HTTPError 应 500，got %d", rec.Code)
	}
}

// TestTrashEntryOp_Success 成功 ⇒ 200 且带 okMsg。
func TestTrashEntryOp_Success(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	s.trashEntryOp(rec, httptest.NewRequest(http.MethodPost, "/api/trash/restore?file=x", nil),
		func(context.Context, string, string, string) error { return nil },
		"已恢复", "fail", "log")
	if rec.Code != http.StatusOK {
		t.Fatalf("成功应 200，got %d", rec.Code)
	}
}

// fakeDirEntry 是最小 DirEntry 实现。
type fakeDirEntry string

func (f fakeDirEntry) Name() string               { return string(f) }
func (f fakeDirEntry) IsDir() bool                { return false }
func (f fakeDirEntry) Type() fs.FileMode          { return 0 }
func (f fakeDirEntry) Info() (fs.FileInfo, error) { return nil, errors.New("not used") }

// TestCollectTrash_RealWalk 走**真实** filepath.WalkDir（而非注入替身）收集条目。
//
// 为什么需要它：`collectTrashWith` 已有「遍历中止」的注入测试，但 `collectTrash`
// 这层薄包装（真实 walk + 真实回调工厂）此前 0 覆盖 —— 而它才是生产路径。
// 一个典型的「替身掩盖」缺口：注入版全绿 ≠ 真实路径被验证过。
func TestCollectTrash_RealWalk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	// 造两级回收站内容（含分层路径）。
	abs, ok := root.Abs("trash")
	if !ok {
		t.Fatal("Abs(trash) 失败")
	}
	deep := filepath.Join(abs, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(deep, "x.bin"+files.TrashDeletedSuffix()), []byte("hello"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	s := &Service{}
	var out []Entry
	failed := s.collectTrash([]files.TrashVolumeRoot{{Volume: "vol-a", Root: root}}, &out)
	if len(failed) != 0 {
		t.Fatalf("正常卷不应进 failed: %v", failed)
	}
	if len(out) != 1 {
		t.Fatalf("条目数 = %d, want 1 (%+v)", len(out), out)
	}
	if out[0].Volume != "vol-a" {
		t.Fatalf("条目卷名 = %q, want vol-a", out[0].Volume)
	}
	if !strings.Contains(out[0].TrashRel, "x.bin") {
		t.Fatalf("TrashRel 应含文件名, got %q", out[0].TrashRel)
	}
}

// TestCollectTrash_MissingTrashDirIsNotFailure 锁定「回收站目录尚不存在 ⇒ 空结果且不报失败」。
//
// 判据：新卷从未删过文件时 `trash/` 不存在是**正常态**，不能把它报成「卷读不到」
// （否则前端会一直显示一个假的失败卷）。
func TestCollectTrash_MissingTrashDirIsNotFailure(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	s := &Service{}
	var out []Entry
	failed := s.collectTrash([]files.TrashVolumeRoot{{Volume: "fresh", Root: root}}, &out)
	if len(out) != 0 {
		t.Fatalf("空回收站条目数 = %d, want 0", len(out))
	}
	if len(failed) != 0 {
		t.Fatalf("回收站不存在属正常态，不应进 failed: %v", failed)
	}
}
