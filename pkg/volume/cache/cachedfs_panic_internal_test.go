// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// cachedfs_panic_internal_test.go 钉住 P1-8：缓存层挂在业务读/写路径上，任何 panic 都不
// 得穿透到 HTTP handler（否则违背「缓存只加速、失败 fail-open」的承诺）。读路径捕获后必须
// 记 degraded 指标并回源；写路径捕获后必须放弃本地副本（Abort）并返回内层结果——绝不能
// 返回半开的句柄或重新消费已经交给内层的输入流。
//
// 注入方式：`CachedFS.panicHook`（生产恒 nil）在**不持锁**的缓存入口触发一次 panic，
// 因此 recover 之后池/状态库的互斥量都处于未锁定状态（用 nil map 之类半锁定形态注入会让
// 测试自身的 Close 死锁，而不是验证 recover）。

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// panicOnce 返回只触发一次的注入钩子（后续调用为空操作，避免把恢复后的回源路径再次打断）。
func panicOnce(op string) func(string) {
	fired := false
	return func(got string) {
		if got == op && !fired {
			fired = true
			panic("注入缓存侧 panic: " + op)
		}
	}
}

// TestCachedFS_OpenReadRecoversFromPoolPanic 读路径 panic 必须回源并计数 degraded。
func TestCachedFS_OpenReadRecoversFromPoolPanic(t *testing.T) {
	t.Parallel()
	const remote = "alice/user/docs/a.txt"
	dir := t.TempDir()
	inner := syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)
	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		strings.NewReader("payload"), 7, 0); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	pool, cfs := panicTestEnv(t, inner)
	cfs.panicHook = panicOnce("openLocalWhole")
	got, rerr := readWholeInternal(t, cfs, remote)
	if rerr != nil || got != "payload" {
		t.Fatalf("panic 恢复后必须回源成功：%q, %v", got, rerr)
	}
	assertPanicRecovered(t, pool)
}

// TestCachedFS_OpenRangeReadRecoversFromPoolPanic 区间读入口 panic 必须 fail-open 透传。
func TestCachedFS_OpenRangeReadRecoversFromPoolPanic(t *testing.T) {
	t.Parallel()
	const remote = "alice/user/docs/b.txt"
	dir := t.TempDir()
	inner := &rangeLocalFS{LocalFS: syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)}
	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		strings.NewReader("0123456789"), 10, 0); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	pool, cfs := panicTestEnv(t, inner)
	cfs.panicHook = panicOnce("OpenRangeRead")
	if got := readRangeInternal(t, cfs, remote, 2, 4); string(got) != "2345" {
		t.Fatalf("panic 恢复后区间读 = %q", got)
	}
	assertPanicRecovered(t, pool)
}

// TestCachedFS_RangeLazyLoadRecoversFromPanic 惰性窗口加载（Read 阶段）panic 必须回落为
// 直接回源，handler 只能看到 inner 的结果。
func TestCachedFS_RangeLazyLoadRecoversFromPanic(t *testing.T) {
	t.Parallel()
	const remote = "alice/user/docs/c.txt"
	dir := t.TempDir()
	inner := &rangeLocalFS{LocalFS: syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)}
	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		strings.NewReader("abcdefghij"), 10, 0); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	pool, cfs := panicTestEnv(t, inner)
	cfs.panicHook = panicOnce("readLocalAt")
	if got := readRangeInternal(t, cfs, remote, 4, 3); string(got) != "efg" {
		t.Fatalf("惰性加载 panic 恢复后区间读 = %q", got)
	}
	assertPanicRecovered(t, pool)
}

// TestCachedFS_WriteFileRecoversFromSettlePanic 收口 panic 必须被捕获：业务返回内层结果、
// 中间文件被回收，绝不允许 panic 穿透。
func TestCachedFS_WriteFileRecoversFromSettlePanic(t *testing.T) {
	t.Parallel()
	const pathWant = "alice/user/docs/d.bin"
	dir := t.TempDir()
	remote := syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)
	pool, cfs := panicTestEnv(t, remote)
	cfs.panicHook = panicOnce("settleTeeWrite")
	if werr := cfs.WriteFile(context.Background(), syncpkg.LogicalKey{}, pathWant,
		bytes.NewReader([]byte("payload")), 7, 0); werr != nil {
		t.Fatalf("收口 panic 不得升级为业务错误：%v", werr)
	}
	if left := stagingTemps(t, pool); len(left) != 0 {
		t.Fatalf("收口 panic 后必须回收 staging：%v", left)
	}
	assertPanicRecovered(t, pool)
	rc, oerr := remote.OpenRead(context.Background(), pathWant)
	if oerr != nil {
		t.Fatalf("远端写入应已完成：%v", oerr)
	}
	defer func() { _ = rc.Close() }()
	if b, rerr := io.ReadAll(rc); rerr != nil || string(b) != "payload" {
		t.Fatalf("远端内容 = %q", b)
	}
}

// TestCachedFS_StatRecoversFromPanic Stat 的缓存侧合成逻辑 panic 必须透传 inner。
func TestCachedFS_StatRecoversFromPanic(t *testing.T) {
	t.Parallel()
	const remote = "alice/user/docs/e.txt"
	dir := t.TempDir()
	inner := syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)
	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		strings.NewReader("xyz"), 3, 0); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	pool, cfs := panicTestEnv(t, inner)
	cfs.panicHook = panicOnce("Stat")
	e, serr := cfs.Stat(context.Background(), remote)
	if serr != nil || e == nil || e.Size != 3 {
		t.Fatalf("panic 恢复后 Stat 应透传 inner：%+v, %v", e, serr)
	}
	assertPanicRecovered(t, pool)
}

// TestCachedFS_BeginTeeWritePanicFailsOpen 写事务开启阶段 panic ⇒ 本次不缓存、直传
// （此时尚未消费输入，fail-open 直传是安全的）。
func TestCachedFS_BeginTeeWritePanicFailsOpen(t *testing.T) {
	t.Parallel()
	const pathWant = "alice/user/docs/f.bin"
	dir := t.TempDir()
	remote := syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)
	pool, cfs := panicTestEnv(t, remote)
	cfs.panicHook = panicOnce("beginTeeWrite")
	if werr := cfs.WriteFile(context.Background(), syncpkg.LogicalKey{}, pathWant,
		strings.NewReader("payload"), 7, 0); werr != nil {
		t.Fatalf("远端写入应成功：%v", werr)
	}
	rc, oerr := remote.OpenRead(context.Background(), pathWant)
	if oerr != nil {
		t.Fatalf("直传内容缺失：%v", oerr)
	}
	defer func() { _ = rc.Close() }()
	if b, rerr := io.ReadAll(rc); rerr != nil || string(b) != "payload" {
		t.Fatalf("远端内容 = %q", b)
	}
	assertPanicRecovered(t, pool)
}

// assertPanicRecovered 断言 panic 记在**独立**计数器上（P2-3：degraded 保留容量语义）。
func assertPanicRecovered(t *testing.T, pool *Pool) {
	t.Helper()
	st := pool.Stats()
	if st.PanicRecovered != 1 {
		t.Fatalf("panic 应记一次 PanicRecovered，got %d", st.PanicRecovered)
	}
	if st.Degraded != 0 {
		t.Fatalf("panic 不得计入 degraded（容量语义）：%d", st.Degraded)
	}
}

// panicTestEnv 构造单盘池与默认 FSOptions 的 CachedFS。
func panicTestEnv(t *testing.T, inner syncpkg.FS) (*Pool, *CachedFS) {
	t.Helper()
	return panicTestEnvWith(t, inner, FSOptions{Volume: "v"})
}

// panicTestEnvWith 构造单盘池与指定 FSOptions 的 CachedFS（独立临时目录，池在用例结束时关闭）。
func panicTestEnvWith(t *testing.T, inner syncpkg.FS, opts FSOptions) (*Pool, *CachedFS) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, perr := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if perr != nil {
		t.Fatalf("Open: %v", perr)
	}
	t.Cleanup(func() { _ = pool.Close() })
	cfs, cerr := NewCachedFS(inner, pool, opts)
	if cerr != nil {
		t.Fatalf("NewCachedFS: %v", cerr)
	}
	return pool, cfs
}

// readWholeInternal 读完整文件（package cache 内的最小版本，外部测试的同名助手不可见）。
func readWholeInternal(t *testing.T, f syncpkg.FS, p string) (string, error) {
	t.Helper()
	rc, err := f.OpenRead(context.Background(), p)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, rerr := io.ReadAll(rc)
	return string(b), rerr
}

// readRangeInternal 经 RangeReader 读区间。
func readRangeInternal(t *testing.T, f syncpkg.FS, p string, off, size int64) []byte {
	t.Helper()
	rr, ok := f.(syncpkg.RangeReader)
	if !ok {
		t.Fatal("被测 FS 未实现 RangeReader")
	}
	rc, err := rr.OpenRangeRead(context.Background(), p, off, size)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	defer func() { _ = rc.Close() }()
	b, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	return b
}

// rangeLocalFS 是带 RangeReader 的本地 FS（触发区间读的惰性窗口路径）。
type rangeLocalFS struct {
	*syncpkg.LocalFS
}

func (f *rangeLocalFS) OpenRangeRead(ctx context.Context, p string, off, size int64) (io.ReadCloser, error) {
	return f.LocalFS.OpenRangeRead(ctx, p, off, size)
}
