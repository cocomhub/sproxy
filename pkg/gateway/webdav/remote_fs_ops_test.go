// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdav_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	webdavgw "github.com/cocomhub/sproxy/pkg/gateway/webdav"
	"github.com/cocomhub/sproxy/pkg/remote"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newSubPathFixture 建「本地卷 + 子路径视图」夹具（root=`sub`）。
func newSubPathFixture(t *testing.T) (syncpkg.FS, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	inner := syncpkg.NewLocalFS(dir, nil)
	return webdavgw.NewSubPathFSForTest(inner, "sub"), dir
}

// TestSubPathFS_Rename_MapsBothSides 锁定 Rename：**源与目标都要加子路径前缀**。
//
// 变异：只给 from 加前缀（或都不加）⇒ 文件落到卷根或找不到源 ⇒ 红。
func TestSubPathFS_Rename_MapsBothSides(t *testing.T) {
	t.Parallel()
	fs, dir := newSubPathFixture(t)
	ctx := context.Background()

	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fs.Rename(ctx, "a.txt", "b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	// 落点必须在 `sub/` 下（不是卷根）。
	if _, err := os.Stat(filepath.Join(dir, "sub", "b.txt")); err != nil {
		t.Fatalf("目标应在 sub/ 下: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err == nil {
		t.Fatal("不得写到卷根（子路径前缀漏加）")
	}
}

// TestSubPathFS_Delete_MapsPath 锁定 Delete 加子路径前缀。
func TestSubPathFS_Delete_MapsPath(t *testing.T) {
	t.Parallel()
	fs, dir := newSubPathFixture(t)
	ctx := context.Background()

	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "d.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fs.Delete(ctx, "d.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "d.txt")); err == nil {
		t.Fatal("sub/d.txt 应已删除")
	}
}

// TestSubPathFS_MakeDir_MapsPath 锁定 MakeDir 加子路径前缀。
func TestSubPathFS_MakeDir_MapsPath(t *testing.T) {
	t.Parallel()
	fs, dir := newSubPathFixture(t)

	if err := fs.MakeDir(context.Background(), "x/y"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "x", "y")); err != nil {
		t.Fatalf("目录应在 sub/x/y: %v", err)
	}
}

// TestNewRemoteHandler_NilHandlerClose 锁定 handlerWithClose 的 Close 在 nil closeFn 时返回 nil
// （零值安全：判据 39）。
func TestNewRemoteHandler_NilHandlerClose(t *testing.T) {
	t.Parallel()
	// 直接构造零值不可行（类型未导出）⇒ 走 NewRemoteHandler 的 nil-dialer 分支不可达 Close。
	// 这里改为断言「nil dialer 返回空 handlerWithClose，其 Close() 不 panic」。
	h, err := webdavgw.NewRemoteHandler(nil, remote.Ref{})
	if err == nil {
		t.Fatal("nil dialer 必须报错")
	}
	if cerr := h.Close(); cerr != nil {
		t.Fatalf("零值 handlerWithClose.Close() 应返回 nil，得到 %v", cerr)
	}
}
