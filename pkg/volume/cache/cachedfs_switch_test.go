// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// cachedfs_switch_test.go 钉住任务 12b 的两条装饰器契约：
//
//  1. 运行期开关（SetEnabled）：关闭 ⇒ 纯透传（不命中旧条目、不回填、不写穿），
//     **不删除**已落盘条目；重新开启后既有条目与回填都恢复。
//  2. Delete 幂等：远端返回 fs.ErrNotExist 视为成功并清理本地条目（远端带外删除
//     后，awaiting_upload/clean 残留不应永久占位）；其它错误仍保留本地副本并原样返回。

import (
	"context"
	"errors"
	stdfs "io/fs"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestCachedFS_SetEnabledControlsHitAndBackfill 锁定运行期开关的读写语义。
func TestCachedFS_SetEnabledControlsHitAndBackfill(t *testing.T) {
	t.Parallel()
	inner := newFakeFS(map[string][]byte{
		"alice/user/a.bin": []byte("hello"),
		"alice/user/b.bin": []byte("bye"),
	})
	pool := newCachePool(t, 1<<20)
	cfs := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "vol"})
	if !cfs.Enabled() {
		t.Fatal("新建的 CachedFS 应默认开启")
	}
	refA := cache.EntryRef{Owner: "alice", Volume: "vol", Path: "alice/user/a.bin"}
	refB := cache.EntryRef{Owner: "alice", Volume: "vol", Path: "alice/user/b.bin"}
	if got := readAll(t, cfs, refA.Path); got != "hello" {
		t.Fatalf("首次读 = %q, want hello", got)
	}
	if _, ok := pool.Lookup(refA); !ok {
		t.Fatal("开启状态下首次读应回填条目")
	}

	// 远端内容变化：开启时仍命中本地旧副本。
	inner.mu.Lock()
	inner.files[refA.Path] = []byte("HELLO")
	inner.mu.Unlock()
	if got := readAll(t, cfs, refA.Path); got != "hello" {
		t.Fatalf("开启时应命中本地缓存，got %q", got)
	}

	// 关闭：纯透传（读到远端新内容），且不为新路径产生条目。
	cfs.SetEnabled(false)
	if cfs.Enabled() {
		t.Fatal("SetEnabled(false) 后应报告关闭")
	}
	if got := readAll(t, cfs, refA.Path); got != "HELLO" {
		t.Fatalf("关闭后应透传远端内容，got %q", got)
	}
	if got := readAll(t, cfs, refB.Path); got != "bye" {
		t.Fatalf("关闭后透传 b, got %q", got)
	}
	if _, ok := pool.Lookup(refB); ok {
		t.Fatal("关闭后不得回填新条目")
	}
	if _, ok := pool.Lookup(refA); !ok {
		t.Fatal("关闭不得删除既有条目（重新开启应可复用）")
	}

	// 重新开启：回填新路径，旧条目仍可用。
	cfs.SetEnabled(true)
	if got := readAll(t, cfs, refB.Path); got != "bye" {
		t.Fatalf("重新开启后读 b = %q", got)
	}
	if _, ok := pool.Lookup(refB); !ok {
		t.Fatal("重新开启后应恢复回填")
	}
}

// deleteMissingFS 的 Delete 恒返回 fs.ErrNotExist（模拟远端对象已被带外删除）。
type deleteMissingFS struct{ *fakeFS }

func (f deleteMissingFS) Delete(context.Context, string) error {
	return &stdfs.PathError{Op: "delete", Path: "remote", Err: stdfs.ErrNotExist}
}

// deleteErrFS 的 Delete 恒返回普通错误（模拟远端故障，必须保留本地副本）。
type deleteErrFS struct{ *fakeFS }

var errFakeDelete = errors.New("远端删除失败")

func (f deleteErrFS) Delete(context.Context, string) error { return errFakeDelete }

// TestCachedFS_DeleteRemoteNotExistIsIdempotentAndInvalidates 锁定 Delete 幂等语义。
// 任务 13-I2 起：删除只清 clean/unverified 缓存副本，**保留 awaiting_upload**（待补传的唯一本地副本）。
func TestCachedFS_DeleteRemoteNotExistIsIdempotentAndInvalidates(t *testing.T) {
	t.Parallel()
	inner := newFakeFS(map[string][]byte{})
	pool := newCachePool(t, 1<<20)
	cfs := mustCachedFS(t, deleteMissingFS{fakeFS: inner}, pool, cache.FSOptions{Volume: "vol"})
	ref := cache.EntryRef{Owner: "alice", Volume: "vol", Path: "alice/user/local.bin"}
	// 造一条 awaiting_upload（远端还没有该对象，属「唯一本地副本」形态）。
	h, err := pool.BeginWrite(ref, 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte("data")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(4, cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
	if _, ok := pool.Lookup(ref); !ok {
		t.Fatal("前置：awaiting_upload 条目应已落盘")
	}
	// 对照：同路径的 clean **窗口部分条目**应被删除路径清掉（前缀命中且非 awaiting_upload）。
	cleanRef := cache.EntryRef{
		Owner: "alice", Volume: "vol", Path: ref.Path,
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	}
	ch, cerr := pool.BeginWrite(cleanRef, 4)
	if cerr != nil {
		t.Fatalf("BeginWrite(clean): %v", cerr)
	}
	if _, werr := ch.Write([]byte("data")); werr != nil {
		t.Fatalf("Write(clean): %v", werr)
	}
	if cerr := ch.Commit(4, cache.StateClean); cerr != nil {
		t.Fatalf("Commit(clean): %v", cerr)
	}

	if derr := cfs.Delete(t.Context(), ref.Path); derr != nil {
		t.Fatalf("远端不存在时 Delete 应视为成功，got %v", derr)
	}
	if rec, ok := pool.Lookup(ref); !ok || rec.State != cache.StateAwaitingUpload {
		t.Fatalf("删除路径不得清除 awaiting_upload 唯一副本：%+v ok=%v", rec, ok)
	}
	if _, ok := pool.Lookup(cleanRef); ok {
		t.Fatal("删除路径应清除 clean 缓存副本")
	}

	// 对照：远端真错误仍保留本地副本并原样返回。
	inner2 := newFakeFS(map[string][]byte{})
	pool2 := newCachePool(t, 1<<20)
	cfs2 := mustCachedFS(t, deleteErrFS{fakeFS: inner2}, pool2, cache.FSOptions{Volume: "vol"})
	ref2 := cache.EntryRef{Owner: "alice", Volume: "vol", Path: "alice/user/keep.bin"}
	h2, err := pool2.BeginWrite(ref2, 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h2.Write([]byte("data")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h2.Commit(4, cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
	if derr := cfs2.Delete(t.Context(), ref2.Path); !errors.Is(derr, errFakeDelete) {
		t.Fatalf("远端真错误应原样返回，got %v", derr)
	}
	if _, ok := pool2.Lookup(ref2); !ok {
		t.Fatal("远端删除失败时必须保留本地副本")
	}
}
