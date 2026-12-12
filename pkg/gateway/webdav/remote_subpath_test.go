// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdav_test

// remote_handler_test.go 钉住两件事（此前覆盖 66%，未跑到的正是这两条）：
//
//  1. **`NewRemoteHandler` 是惰性装配**：构造阶段不拨号（拨号发生在首次 I/O），因此
//     「dialer 可用但目标不可达」不该让装配失败；`Close` 必须幂等（http.Server 关闭与
//     defer 双调用是常态）。
//  2. **`subPathFS` 必须逐方法透传**：它把 WebDAV 根对准卷内子路径，**任一方法漏映射**
//     都会造成「读写落在卷根而不是子目录」——表现为数据写错位置（比报错更糟），
//     所以写/改/删/读都要断言落到 `root/` 之下。

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	webdavgw "github.com/cocomhub/sproxy/pkg/gateway/webdav"
	"github.com/cocomhub/sproxy/pkg/gateway/webdav/webdavtest"
	"github.com/cocomhub/sproxy/pkg/remote"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// deadDialer 永远不会成功拨号（用于断言「构造阶段不拨号」）。
func deadDialer() remote.Dialer {
	return remote.DialerFunc(func(context.Context, string) (net.Conn, error) {
		return nil, errors.New("dial 不应在构造阶段被调用")
	})
}

// TestNewRemoteHandler_LazyAndIdempotentClose：构造不拨号、Close 幂等。
func TestNewRemoteHandler_LazyAndIdempotentClose(t *testing.T) {
	t.Parallel()
	h, err := webdavgw.NewRemoteHandler(deadDialer(), remote.Ref{Node: "node-a", Volume: "v1"})
	if err != nil {
		t.Fatalf("构造阶段不应失败（惰性装配，不拨号）: %v", err)
	}
	if h.Handler == nil {
		t.Fatal("handler 不应为 nil")
	}
	// 双 Close（http.Server 关闭 + defer 是常态）；第二次不得报错也不得 panic。
	if err := h.Close(); err != nil {
		t.Fatalf("首次 Close: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close 必须幂等: %v", err)
	}
}

// TestNewRemoteHandler_RefPathWrapsSubPath：ref.Path 非空时根对准该子路径。
func TestNewRemoteHandler_RefPathWrapsSubPath(t *testing.T) {
	t.Parallel()
	h, err := webdavgw.NewRemoteHandler(deadDialer(), remote.Ref{Node: "node-a", Volume: "v1", Path: "sub"})
	if err != nil {
		t.Fatalf("Ref.Path 非空也应能装配: %v", err)
	}
	defer func() { _ = h.Close() }()
	// 只断言装配成功：真实 I/O 会走拨号（deadDialer 必然失败），协议行为由
	// TestSubPathFS_* 用内存 FS 覆盖。
	if h.Handler == nil {
		t.Fatal("handler 不应为 nil")
	}
}

// TestSubPathFS_WriteOpsMappedUnderRoot：写/改/删/建目录都必须落到 root/ 之下。
func TestSubPathFS_WriteOpsMappedUnderRoot(t *testing.T) {
	t.Parallel()
	inner := webdavtest.NewMemFS()
	fs := webdavgw.NewSubPathFSForTest(inner, "sub")
	ctx := t.Context()

	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.txt", strings.NewReader("A"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if e, err := inner.Stat(ctx, "sub/a.txt"); err != nil || e == nil {
		t.Fatalf("写入必须落在 sub/a.txt（不得写到卷根）: entry=%+v err=%v", e, err)
	}
	// MemFS 的缺失语义是 (nil, nil) ⇒ 必须判条目为 nil，不能只看 err。
	if e, err := inner.Stat(ctx, "a.txt"); err == nil && e != nil {
		t.Fatalf("卷根 a.txt 不应存在（映射漏了会把数据写错位置）: %+v", e)
	}

	if err := fs.Rename(ctx, "a.txt", "b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if e, err := inner.Stat(ctx, "sub/b.txt"); err != nil || e == nil {
		t.Fatalf("重命名目标应落在 sub/b.txt: entry=%+v err=%v", e, err)
	}
	if e, err := inner.Stat(ctx, "sub/a.txt"); err == nil && e != nil {
		t.Fatalf("重命名后源应消失: %+v", e)
	}

	rc, err := fs.OpenRead(ctx, "b.txt")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "A" {
		t.Fatalf("读到的内容 = %q（必须读 root 下同名对象）", body)
	}

	if err := fs.MakeDir(ctx, "d"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if e, err := inner.Stat(ctx, "sub/d"); err != nil || e == nil {
		t.Fatalf("建目录应落在 sub/d: entry=%+v err=%v", e, err)
	}

	if err := fs.Delete(ctx, "b.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if e, err := inner.Stat(ctx, "sub/b.txt"); err == nil && e != nil {
		t.Fatalf("删除应移除 sub/b.txt: %+v", e)
	}
}

// TestSubPathFS_EmptyRootIsIdentity：root 为空 ⇒ 路径原样透传（不得平白拼出 "/"）。
func TestSubPathFS_EmptyRootIsIdentity(t *testing.T) {
	t.Parallel()
	inner := webdavtest.NewMemFS()
	fs := webdavgw.NewSubPathFSForTest(inner, "")
	ctx := t.Context()

	if err := fs.MakeDir(ctx, "dir"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if e, err := inner.Stat(ctx, "dir"); err != nil || e == nil {
		t.Fatalf("root 为空时路径必须原样透传: entry=%+v err=%v", e, err)
	}
	if _, err := fs.Stat(ctx, "dir"); err != nil {
		t.Fatalf("Stat: %v", err)
	}
}

// prefixFS 返回**固定**条目集合，用来精确驱动 trimPrefix 的边界分支
// （真实 FS 很难造出「条目路径恰好等于 root」与「同前缀但无边界」两种形态）。
type prefixFS struct {
	*webdavtest.MemFS
}

func (f prefixFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	return []syncpkg.Entry{
		{Path: "sub", Name: "sub", IsDir: true},      // 恰好等于 root ⇒ 映射为 ""
		{Path: "submarine/x.txt", Name: "x.txt"},     // 同前缀但无 `/` 边界 ⇒ 原样保留
		{Path: "sub/inside.txt", Name: "inside.txt"}, // 正常子路径 ⇒ 去前缀
		{Path: "other.txt", Name: "other.txt"},       // 不相关 ⇒ 原样保留
	}, nil
}

func (f prefixFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	// 根 Stat 返回「路径等于 root」的形态，驱动 trimPrefix 的相等分支。
	if p == "sub" {
		return &syncpkg.Entry{Path: "sub", Name: "sub", IsDir: true}, nil
	}
	return &syncpkg.Entry{Path: p, Name: "x"}, nil
}

// TestSubPathFS_TrimPrefixBoundaries：去前缀只在**路径段边界**上生效。
//
// 为什么必须锁：`submarine/x.txt` 若被误判为子路径（`strings.TrimPrefix` 式的朴素实现），
// WebDAV 会把**兄弟目录**的内容暴露成自己根下的条目 —— 越界可见。
func TestSubPathFS_TrimPrefixBoundaries(t *testing.T) {
	t.Parallel()
	fs := webdavgw.NewSubPathFSForTest(&prefixFS{MemFS: webdavtest.NewMemFS()}, "sub")
	ctx := t.Context()

	entries, err := fs.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	byName := map[string]string{}
	for _, e := range entries {
		byName[e.Name] = e.Path
	}
	if got := byName["sub"]; got != "" {
		t.Fatalf("条目路径恰好等于 root 时应映射为空路径，got %q", got)
	}
	if got := byName["x.txt"]; got != "submarine/x.txt" {
		t.Fatalf("同前缀但无 `/` 边界必须原样保留，got %q", got)
	}
	if got := byName["inside.txt"]; got != "inside.txt" {
		t.Fatalf("正常子路径应去前缀，got %q", got)
	}
	if got := byName["other.txt"]; got != "other.txt" {
		t.Fatalf("不相关路径应原样保留，got %q", got)
	}

	e, err := fs.Stat(ctx, "")
	if err != nil || e == nil {
		t.Fatalf("Stat root: entry=%+v err=%v", e, err)
	}
	if e.Path != "" {
		t.Fatalf("根 Stat 的 Path 应去前缀为空，got %q", e.Path)
	}
	// Stat 返回副本：不得改写底层条目的 Path（底层对象共享，改它=污染源数据）。
	inner := &prefixFS{MemFS: webdavtest.NewMemFS()}
	fs2 := webdavgw.NewSubPathFSForTest(inner, "sub")
	if _, err := fs2.Stat(ctx, ""); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if e, _ := inner.Stat(ctx, "sub"); e == nil || e.Path != "sub" {
		t.Fatalf("底层条目 Path 不得被装饰器改写，got %+v", e)
	}
}
