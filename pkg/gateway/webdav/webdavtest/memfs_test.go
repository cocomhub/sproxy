// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavtest

import (
	"context"
	"errors"
	"io"
	"net/http"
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
