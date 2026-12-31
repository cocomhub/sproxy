// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package leader

// process_lock_adopt_test.go 锁定**优雅重启的锁继承**与纯函数边界（此前 `AdoptFileLock` 0%、
// `File`/`Path` 0%、`growRetryBackoff` 0%）。
//
// 为什么 AdoptFileLock 必须严格校验「继承 fd 与 path 是同一文件」：
// 继承的 open file description 已持有锁；若 fd 指向的不是期望的锁文件（路径被换/传错），
// 新进程会以为自己持有该路径的锁 ⇒ **两个主节点**（split-brain 写）。
//
// Release 的语义是「只关本端 fd，不主动解锁」：优雅重启时子进程仍持有同一锁的继承 fd，
// 显式解锁会让其它进程在父进程退出前抢到锁。

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// openFD 打开文件并返回**复制**出来的 fd（所有权移交给 AdoptFileLock）。
//
// 为什么必须复制（而不是直接交 `os.File.Fd()`）：`AdoptFileLock` 会接管并 Close 它；
// 原 `*os.File` 的内层 finalizer 之后仍会再关一次同一 fd 号（可能已被别人复用）⇒
// 偶发破坏并行用例的文件锁（Windows 实测：同包全量 7/12 偶发失败）。原句柄由
// 本函数登记 t.Cleanup 关闭。
func openFD(t *testing.T, path string) int {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("打开 %q: %v", path, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return dupTestFD(t, f)
}

// TestAdoptFileLock_RejectsMismatchedPath：fd 与 path 不是同一文件 ⇒ 报错（防 split-brain）。
func TestAdoptFileLock_RejectsMismatchedPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lockA := filepath.Join(dir, "a.lock")
	lockB := filepath.Join(dir, "b.lock")
	if err := os.WriteFile(lockA, nil, 0o600); err != nil {
		t.Fatalf("写 a.lock: %v", err)
	}
	if err := os.WriteFile(lockB, nil, 0o600); err != nil {
		t.Fatalf("写 b.lock: %v", err)
	}
	fd := openFD(t, lockB)
	got, err := AdoptFileLock(fd, lockA)
	if err == nil {
		_ = got.Release()
		t.Fatal("fd 与 path 不是同一文件必须报错（否则新进程以为自己持有 a.lock）")
	}
}

// TestAdoptFileLock_AdoptsAndReleases：合法 fd ⇒ 接管成功；File/Path 可读；Release 幂等。
func TestAdoptFileLock_AdoptsAndReleases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock := filepath.Join(dir, "real.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatalf("写锁文件: %v", err)
	}
	// 模拟继承：本进程先非阻塞拿到锁，再把 fd 交给 Adopt。
	held, err := AcquireFileLockNonBlocking(lock)
	if err != nil {
		t.Fatalf("AcquireFileLockNonBlocking: %v", err)
	}
	t.Cleanup(func() { _ = held.Release() })
	fd := openFD(t, lock)

	adopted, aerr := AdoptFileLock(fd, lock)
	if aerr != nil {
		t.Fatalf("AdoptFileLock: %v", aerr)
	}
	if adopted.Path() != lock {
		t.Fatalf("Path() = %q，want %q", adopted.Path(), lock)
	}
	if adopted.File() == nil {
		t.Fatal("接管后 File() 不得为 nil（优雅重启要经 ExtraFiles 继续传递）")
	}
	if rerr := adopted.Release(); rerr != nil {
		t.Fatalf("Release: %v", rerr)
	}
	if adopted.File() != nil {
		t.Fatal("Release 后 File() 应为 nil")
	}
	if rerr := adopted.Release(); rerr != nil {
		t.Fatalf("Release 幂等应返回 nil，got %v", rerr)
	}
	if adopted.Path() != lock {
		t.Fatalf("Release 后 Path() 仍应可读，got %q", adopted.Path())
	}
}

// TestAdoptFileLock_InvalidInputs：非法 fd/path、不存在的路径 ⇒ 报错（不 panic）。
//
// 所有权口径：`AdoptFileLock` 在**包裹前**早退（负 fd / 空 path）时不接手 fd —— 调用方
// 仍须自己关；进入包裹后的错误路径由它关闭。测试按此回收，否则 Windows 上残留句柄
// 会让 `t.TempDir` 的 RemoveAll 报「文件被占用」。
func TestAdoptFileLock_InvalidInputs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock := filepath.Join(dir, "x.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatalf("写锁文件: %v", err)
	}
	if _, err := AdoptFileLock(-1, lock); err == nil {
		t.Fatal("负 fd 必须报错")
	}

	// 空 path：早退不接手 fd ⇒ 测试自己关。
	fd := openFD(t, lock)
	if _, err := AdoptFileLock(fd, ""); err == nil {
		t.Fatal("空 path 必须报错")
	}
	closeTestFD(fd)

	// 路径不存在：Adopt 已接手并关闭该 fd（不再由测试关）。
	fd2 := openFD(t, lock)
	if _, err := AdoptFileLock(fd2, filepath.Join(dir, "missing.lock")); err == nil {
		t.Fatal("路径不存在必须报错")
	}
}

// TestFileLock_NilAndEmptyPath：nil 接收者与空 path 的边界。
func TestFileLock_NilAndEmptyPath(t *testing.T) {
	t.Parallel()
	var nilLock *FileLock
	if nilLock.File() != nil {
		t.Fatal("nil FileLock.File() 应为 nil")
	}
	if nilLock.Path() != "" {
		t.Fatal("nil FileLock.Path() 应为空")
	}
	if err := nilLock.Release(); err != nil {
		t.Fatalf("nil FileLock.Release() 应为 nil，got %v", err)
	}
	if _, err := AcquireFileLockNonBlocking(""); err == nil {
		t.Fatal("空 path 必须报错")
	}
	// 已占用 ⇒ 包装 ErrFileLockBusy。
	dir := t.TempDir()
	lock := filepath.Join(dir, "busy.lock")
	first, err := AcquireFileLockNonBlocking(lock)
	if err != nil {
		t.Fatalf("首次加锁: %v", err)
	}
	t.Cleanup(func() { _ = first.Release() })
	if _, err := AcquireFileLockNonBlocking(lock); !errors.Is(err, ErrFileLockBusy) {
		t.Fatalf("重复加锁应包装 ErrFileLockBusy，got %v", err)
	}
}

// TestGrowRetryBackoff：指数退避 1s→2s→4s→8s→封顶 10s（且不倒退）。
func TestGrowRetryBackoff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, want time.Duration
	}{
		{time.Second, 2 * time.Second},
		{2 * time.Second, 4 * time.Second},
		{4 * time.Second, 8 * time.Second},
		{8 * time.Second, 10 * time.Second}, // 翻倍到 16s 被夹到 10s
		{10 * time.Second, 10 * time.Second},
	}
	for _, c := range cases {
		d := c.in
		growRetryBackoff(&d)
		if d != c.want {
			t.Fatalf("growRetryBackoff(%v) = %v，want %v", c.in, d, c.want)
		}
	}
}

// TestEffectiveLeaseParams：续租间隔/租约时长的归一三态（0/负值回落）。
func TestEffectiveLeaseParams(t *testing.T) {
	t.Parallel()
	g := &WriteGuard{}
	cases := []struct {
		name                  string
		interval, ttl         time.Duration
		wantInterval, wantTTL time.Duration
	}{
		{"显式", 5 * time.Second, 20 * time.Second, 5 * time.Second, 20 * time.Second},
		{"间隔缺省取 ttl/3", 0, 30 * time.Second, 10 * time.Second, 30 * time.Second},
		{"间隔与 ttl 都缺省 ⇒ 1s / 30s", 0, 0, time.Second, 30 * time.Second},
		{"负间隔 ⇒ ttl/3", -time.Second, 9 * time.Second, 3 * time.Second, 9 * time.Second},
		{"tll 太小使 ttl/3 归零 ⇒ 1s", 0, time.Nanosecond, time.Second, time.Nanosecond},
	}
	for _, c := range cases {
		iv, ttl := g.effectiveLeaseParams(c.interval, c.ttl)
		if iv != c.wantInterval || ttl != c.wantTTL {
			t.Fatalf("%s：got (%v,%v)，want (%v,%v)", c.name, iv, ttl, c.wantInterval, c.wantTTL)
		}
	}
}
