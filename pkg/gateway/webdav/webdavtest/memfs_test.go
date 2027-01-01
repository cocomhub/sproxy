// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavtest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestMemFS_Contract 钉住夹具符合 `sync.FS` 契约的关键点（它被两个测试包共用，
// 语义漂移会让 WebDAV 用例在不该红的地方红、在不该绿的地方绿）：
//   - 缺失路径：`Stat` 返回 (nil, nil)、`ListDir` 返回 notExist 错误（与生产 LocalFS 一致）；
//   - 写文件自动补父目录（WebDAV PUT 依赖）；
//   - Rename 同时搬内容与子目录标记；
//   - Delete 递归删子树；MakeDir 幂等。
func TestMemFS_Contract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := NewMemFS()

	if e, err := fs.Stat(ctx, "nope"); err != nil || e != nil {
		t.Fatalf("Stat 缺失必须 (nil,nil)，got (%v,%v)", e, err)
	}
	if _, err := fs.ListDir(ctx, "nope"); !errors.Is(err, osErrNotExist) {
		t.Fatalf("ListDir 缺失必须返回不存在哨兵，got %v", err)
	}

	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/b/c.txt", stringsReader("hi"), 2, 1); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if e, serr := fs.Stat(ctx, "a/b/c.txt"); serr != nil || e == nil || e.IsDir || e.Size != 2 {
		t.Fatalf("写后 Stat = (%v,%v)", e, serr)
	}
	if e, perr := fs.Stat(ctx, "a/b"); perr != nil || e == nil || !e.IsDir {
		t.Fatalf("父目录应自动创建为目录，got (%v,%v)", e, perr)
	}

	if rerr := fs.Rename(ctx, "a/b/c.txt", "a/d.txt"); rerr != nil {
		t.Fatalf("Rename: %v", rerr)
	}
	if e, _ := fs.Stat(ctx, "a/b/c.txt"); e != nil {
		t.Fatal("Rename 后源必须不存在")
	}
	if e, _ := fs.Stat(ctx, "a/d.txt"); e == nil || e.Size != 2 {
		t.Fatal("Rename 后目标必须存在且大小不变")
	}

	if derr := fs.Delete(ctx, "a"); derr != nil {
		t.Fatalf("Delete: %v", derr)
	}
	if e, _ := fs.Stat(ctx, "a/d.txt"); e != nil {
		t.Fatal("Delete 必须递归删除子树")
	}

	if err := fs.MakeDir(ctx, "x/y"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if err := fs.MakeDir(ctx, "x/y"); err != nil {
		t.Fatalf("MakeDir 必须幂等，got %v", err)
	}
	if e, _ := fs.Stat(ctx, "x/y"); e == nil || !e.IsDir {
		t.Fatal("MakeDir 后必须是目录")
	}

	rc, err := fs.OpenRead(ctx, "missing")
	if err == nil {
		_ = rc.Close()
		t.Fatal("OpenRead 缺失必须报错")
	}
}

func stringsReader(s string) io.Reader { return strings.NewReader(s) }

// TestDoRequest_AppliesHeaders 钉住 DoRequest 的两个要点：headers 逐个写入、body 原样递交。
func TestDoRequest_AppliesHeaders(t *testing.T) {
	t.Parallel()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Depth"); got != "1" {
			t.Errorf("Depth 头未透传: %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != "payload" {
			t.Errorf("body = %q", body)
		}
		w.WriteHeader(http.StatusCreated)
	})
	resp := DoRequest(t, h, http.MethodPut, "/x.txt", []byte("payload"), map[string]string{"Depth": "1"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// TestMemFS_ListDir_Nested 锁定 ListDir 的**单层**语义（WebDAV PROPFIND Depth:1 依赖）：
//   - 只返回直接子项（深层文件/目录不出现在父级列表里）；
//   - 目录即便**没有任何文件**也要出现（collectDirEntries 分支）；
//   - 同名文件与目录不重复（seen 去重）。
func TestMemFS_ListDir_Nested(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := NewMemFS()
	if err := fs.MakeDir(ctx, "empty/deep"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "d1/f1.txt", stringsReader("ab"), 2, 1); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "d1/sub/f2.txt", stringsReader("xyz"), 3, 1); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "top.txt", stringsReader("t"), 1, 1); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	names := func(entries []syncpkg.Entry) map[string]bool {
		out := map[string]bool{}
		for _, e := range entries {
			if out[e.Name] {
				t.Errorf("ListDir 返回重复条目 %q", e.Name)
			}
			out[e.Name] = e.IsDir
		}
		return out
	}

	root, err := fs.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("ListDir(root): %v", err)
	}
	got := names(root)
	if !got["d1"] || !got["empty"] {
		t.Fatalf("根列表应含目录 d1 与 empty（空目录也要出现），got %v", got)
	}
	if isDir, ok := got["top.txt"]; !ok || isDir {
		t.Fatalf("根列表应含**文件** top.txt，got %v", got)
	}
	if _, ok := got["d2"]; ok {
		t.Fatalf("单层语义：深层条目不得到根列表，got %v", got)
	}

	d1, err := fs.ListDir(ctx, "d1")
	if err != nil {
		t.Fatalf("ListDir(d1): %v", err)
	}
	got1 := names(d1)
	if !got1["sub"] {
		t.Fatalf("d1 列表应含目录 sub，got %v", got1)
	}
	if isDir, ok := got1["f1.txt"]; !ok || isDir {
		t.Fatalf("d1 列表应含**文件** f1.txt，got %v", got1)
	}
	if _, ok := got1["f2.txt"]; ok {
		t.Fatalf("单层语义：d1 不得到出 f2.txt，got %v", got1)
	}
	// 路径字段带完整前缀（WebDAV href 拼接依赖它）。
	for _, e := range d1 {
		if !strings.HasPrefix(e.Path, "d1/") {
			t.Fatalf("ListDir 子目录条目的 Path 应带前缀 d1/，got %q", e.Path)
		}
	}
}

// TestMemFS_Rename_Directory 锁定**目录重命名**（迁移所有前缀条目与子目录标记）：
// 此前用例只覆盖文件重命名 ⇒ 目录分支 0 覆盖。
func TestMemFS_Rename_Directory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := NewMemFS()
	for _, p := range []string{"src/a.txt", "src/sub/b.txt"} {
		if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, p, stringsReader("12"), 2, 1); err != nil {
			t.Fatalf("WriteFile(%s): %v", p, err)
		}
	}
	if err := fs.Rename(ctx, "src", "dst"); err != nil {
		t.Fatalf("目录 Rename: %v", err)
	}
	if e, _ := fs.Stat(ctx, "src/a.txt"); e != nil {
		t.Fatal("目录 Rename 后源条目必须消失")
	}
	if e, _ := fs.Stat(ctx, "src"); e != nil {
		t.Fatal("目录 Rename 后源目录必须消失")
	}
	if e, _ := fs.Stat(ctx, "dst/a.txt"); e == nil || e.Size != 2 {
		t.Fatalf("目录 Rename 后目标条目必须存在: %v", e)
	}
	if e, _ := fs.Stat(ctx, "dst/sub/b.txt"); e == nil || e.Size != 2 {
		t.Fatalf("目录 Rename 必须递归迁移子目录条目: %v", e)
	}
	if e, _ := fs.Stat(ctx, "dst/sub"); e == nil || !e.IsDir {
		t.Fatalf("目录 Rename 必须迁移子目录标记: %v", e)
	}
}

// TestMemFS_Rename_NoopAndMissing 锁定 Rename 的两个边界：同名 noop 成功；源不存在报 notExist。
func TestMemFS_Rename_NoopAndMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := NewMemFS()
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.txt", stringsReader("1"), 1, 1); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fs.Rename(ctx, "a.txt", "a.txt"); err != nil {
		t.Fatalf("同名 Rename 应 noop 成功，got %v", err)
	}
	if e, _ := fs.Stat(ctx, "a.txt"); e == nil {
		t.Fatal("同名 Rename 不得删掉原条目")
	}
	if err := fs.Rename(ctx, "missing", "x"); !errors.Is(err, osErrNotExist) {
		t.Fatalf("缺失源 Rename 必须返回 notExist，got %v", err)
	}
}

// TestNotExistError_MatchesOSNotExist 锁定夹具哨兵的 errors.Is 语义（生产 LocalFS 缺失返回 os.ErrNotExist）。
func TestNotExistError_MatchesOSNotExist(t *testing.T) {
	t.Parallel()
	if got := osErrNotExist.Error(); got != "file does not exist" {
		t.Fatalf("Error() = %q", got)
	}
	if !errors.Is(osErrNotExist, os.ErrNotExist) {
		t.Fatal("夹具哨兵必须能被 errors.Is(os.ErrNotExist) 命中（sync.FS 契约）")
	}
	if errors.Is(osErrNotExist, errors.New("other")) {
		t.Fatal("不得误匹配其它错误")
	}
}
