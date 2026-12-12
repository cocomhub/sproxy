// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

// destructive_ops_test.go 覆盖外部卷的**破坏性/事务性**操作（此前 0% 覆盖）：
// `DeleteExternalTree` / `MapExternalDeleteErr` / `CopyThenDelete`。
//
// 为什么必须锁：这三处都在「数据可能丢」的路径上，而错误方向**不会报错**：
//   - 递归删除顺序写错（先删目录后删子项）⇒ 部分后端会残留孤儿对象，或删到一半失败留下半态；
//   - 深度无上限 ⇒ 异常后端/键空间环把进程拖死；
//   - `CopyThenDelete` 先删后写 ⇒ **直接丢数据**（崩溃窗口 = 内容消失）；本实现必须
//     「写成功后才删源」，崩溃只留双份（fail-safe）。
//   - 出错映射：封印必须 409（可重试/换路径），其它 IO 必须 500（不得伪装成功）。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// localTree 在临时目录里造一棵树并返回 LocalFS + 根（真实 FS 语义：ListDir 返回目录条目）。
func localTree(t *testing.T) (syncpkg.FS, string) {
	t.Helper()
	root := t.TempDir()
	for _, rel := range []string{"user/tree/a.txt", "user/tree/sub/b.txt"} {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(rel), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	return syncpkg.NewLocalFS(root, nil), root
}

// TestDeleteExternalTree_LeafFirstThenDir：先删子文件/子目录，最后删目录自身。
func TestDeleteExternalTree_LeafFirstThenDir(t *testing.T) {
	t.Parallel()
	fsys, root := localTree(t)
	svc := New(Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	if err := svc.DeleteExternalTree(t.Context(), fsys, "user/tree", 0); err != nil {
		t.Fatalf("DeleteExternalTree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "user", "tree")); !os.IsNotExist(err) {
		t.Fatalf("整棵目录树必须被删除（含目录自身）: err=%v", err)
	}
	// 上级目录保留（只删目标子树）。
	if _, err := os.Stat(filepath.Join(root, "user")); err != nil {
		t.Fatalf("上级目录不得被删: %v", err)
	}
}

// TestDeleteExternalTree_DepthCap：超过深度上限 ⇒ 明确错误（不得无限递归）。
func TestDeleteExternalTree_DepthCap(t *testing.T) {
	t.Parallel()
	fsys, _ := localTree(t)
	svc := New(Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	err := svc.DeleteExternalTree(t.Context(), fsys, "user/tree", MaxExternalTreeDepth+1)
	if err == nil || !strings.Contains(err.Error(), "层级过深") {
		t.Fatalf("超过深度上限必须明确报错，got %v", err)
	}
}

// TestDeleteExternalTree_ListErrorIs500：列目录失败 ⇒ 500（且不得静默成功）。
func TestDeleteExternalTree_ListErrorIs500(t *testing.T) {
	t.Parallel()
	fsys := &listErrFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	svc := New(Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	err := svc.DeleteExternalTree(t.Context(), fsys, "user/tree", 0)
	var httpErr *files.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusInternalServerError {
		t.Fatalf("列目录失败必须映射 500，got %v", err)
	}
}

// listErrFS 让 ListDir 恒失败（其余行为透传 LocalFS）。
type listErrFS struct{ syncpkg.FS }

func (f *listErrFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	return nil, errors.New("backend down")
}

// TestMapExternalDeleteErr_SealedIs409：封印 ⇒ 409（可换路径），其它 IO ⇒ 500。
func TestMapExternalDeleteErr_SealedIs409(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var httpErr *files.HTTPError
	sealed := f.svc.MapExternalDeleteErr(context.Background(), "k", storage.ErrSealed)
	if !errors.As(sealed, &httpErr) || httpErr.Status != http.StatusConflict {
		t.Fatalf("封印必须映射 409，got %v", sealed)
	}
	other := f.svc.MapExternalDeleteErr(context.Background(), "k", errors.New("io boom"))
	if !errors.As(other, &httpErr) || httpErr.Status != http.StatusInternalServerError {
		t.Fatalf("其它 IO 必须映射 500，got %v", other)
	}
	// 文案不得回显底层错误（避免把后端内部信息透给用户）。
	if strings.Contains(other.Error(), "io boom") {
		t.Fatalf("用户文案不得携带底层错误细节: %q", other)
	}
}

// TestCopyThenDelete_WritesThenDeletesSource：成功路径下目标内容正确且源被删。
func TestCopyThenDelete_WritesThenDeletesSource(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.put("src.txt", "payload")

	if err := CopyThenDelete(context.Background(), fs, "src.txt", "dst.txt"); err != nil {
		t.Fatalf("CopyThenDelete: %v", err)
	}
	if !fs.has("dst.txt") {
		t.Fatal("目标必须存在")
	}
	if fs.has("src.txt") {
		t.Fatal("写成功后必须删源")
	}
	if got := string(fs.files["dst.txt"]); got != "payload" {
		t.Fatalf("目标内容必须与源一致，got %q", got)
	}
}

// TestCopyThenDelete_WriteFailureKeepsSource：**写失败不得删源**（否则丢数据）。
func TestCopyThenDelete_WriteFailureKeepsSource(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.put("src.txt", "payload")
	fs.fail = errors.New("write boom")

	err := CopyThenDelete(context.Background(), fs, "src.txt", "dst.txt")
	if err == nil {
		t.Fatal("写失败必须返回错误")
	}
	if !fs.has("src.txt") {
		t.Fatal("写失败时**绝不能**删源（崩溃窗口只会留双份，不得丢数据）")
	}
}

// TestCopyThenDelete_StatFailure：源 stat 失败 ⇒ 立即返回错误，不做任何写/删。
func TestCopyThenDelete_StatFailure(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.fail = errors.New("stat boom")
	if err := CopyThenDelete(context.Background(), fs, "missing.txt", "dst.txt"); err == nil {
		t.Fatal("源 stat 失败必须返回错误")
	}
	if fs.has("dst.txt") {
		t.Fatal("stat 失败不得写目标")
	}
}

// TestCopyThenDelete_OpenReadFailure：读失败同样不得写/删。
func TestCopyThenDelete_OpenReadFailure(t *testing.T) {
	t.Parallel()
	fs := &openFailFS{memFS: newMemFS()}
	fs.put("src.txt", "payload")
	if err := CopyThenDelete(context.Background(), fs, "src.txt", "dst.txt"); err == nil {
		t.Fatal("OpenRead 失败必须返回错误")
	}
	if !fs.has("src.txt") {
		t.Fatal("读失败不得删源")
	}
}

// openFailFS 让 OpenRead 恒失败（其余行为同 memFS）。
type openFailFS struct{ *memFS }

func (f *openFailFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("open boom")
}

// TestCopyThenDelete_SourceStable：源内容被完整复制（流式，大内容一致）。
func TestCopyThenDelete_SourceStable(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	body := strings.Repeat("x", 100_000)
	fs.put("big.txt", body)
	if err := CopyThenDelete(context.Background(), fs, "big.txt", "big-copy.txt"); err != nil {
		t.Fatalf("CopyThenDelete: %v", err)
	}
	if got := string(fs.files["big-copy.txt"]); got != body {
		t.Fatalf("大内容必须完整复制: len=%d want %d", len(got), len(body))
	}
}
