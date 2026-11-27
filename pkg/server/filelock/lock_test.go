// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filelock

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestLock_Unlock_Relock 验证同一文件的加锁 → 解锁 → 再加锁全链路成功
// （Unix flock 语义；Windows 上 Lock/Unlock 是空操作，同样恒成功）。
func TestLock_Unlock_Relock(t *testing.T) {
	t.Parallel()
	dir := testutil.MkdirTemp(t, "filelock-relock-")
	path := filepath.Join(dir, "count")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开计数文件: %v", err)
	}
	defer f.Close()

	if err := Lock(f); err != nil {
		t.Fatalf("首次加锁: %v", err)
	}
	if err := Unlock(f); err != nil {
		t.Fatalf("解锁: %v", err)
	}
	if err := Lock(f); err != nil {
		t.Fatalf("解锁后再次加锁: %v", err)
	}
	if err := Unlock(f); err != nil {
		t.Fatalf("再次解锁: %v", err)
	}
}

// TestLock_ClosedFileErrorPath 验证失败路径：Unix 上对已关闭文件加锁返回错误
// （fd 无效 ⇒ flock EBADF）；Windows 的降级实现是空操作，不触任何系统调用，
// 故恒返回 nil——平台差异在此显式断言，避免误以为 Windows 也具备跨进程互斥。
func TestLock_ClosedFileErrorPath(t *testing.T) {
	t.Parallel()
	dir := testutil.MkdirTemp(t, "filelock-closed-")
	path := filepath.Join(dir, "count")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开计数文件: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("关闭计数文件: %v", err)
	}

	lockErr := Lock(f)
	if runtime.GOOS == "windows" {
		if lockErr != nil {
			t.Fatalf("Windows 降级实现应为空操作返回 nil, got %v", lockErr)
		}
		return
	}
	if lockErr == nil {
		t.Fatal("Unix 上对已关闭文件加锁必须返回错误（fd 无效）")
	}
}

// TestLockNonBlocking_BusyOrNoop 非阻塞加锁：无跨进程锁的平台（Windows）恒成功；具备跨进程
// 锁的平台用**子进程**持有锁，断言父进程立即拿到 ErrBusy（**不阻塞**——这正是缓存池启动互斥
// 需要的语义：被占用就禁用该池，绝不能把启动挂死）。
//
// 为什么必须用子进程：部分平台（BSD/macOS 的 flock 实现）同进程内对同一文件的两次
// open+flock 不会互斥，同进程双句柄断言会在那里假红/假绿；跨进程是唯一稳定判据。
func TestLockNonBlocking_BusyOrNoop(t *testing.T) {
	t.Parallel()
	path := filepath.Join(testutil.MkdirTemp(t, "filelock-nb-"), "count")
	first, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开计数文件: %v", err)
	}
	defer first.Close()
	if !CrossProcessLocking {
		// 无跨进程锁实现（Windows 空操作）⇒ 加锁恒成功，无竞争可测。
		if lerr := LockNonBlocking(first); lerr != nil {
			t.Fatalf("本平台无跨进程锁（空操作）应恒成功, got %v", lerr)
		}
		_ = Unlock(first)
		return
	}
	// 子进程持有锁，直到父进程写入 stdin 才退出。
	hold := startLockHolder(t, path)
	waitForBusy(t, hold)

	second, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开第二个句柄: %v", err)
	}
	defer second.Close()
	if lockErr := LockNonBlocking(second); !errors.Is(lockErr, ErrBusy) {
		t.Fatalf("其它进程已持有锁时非阻塞加锁应返回 ErrBusy（不阻塞）, got %v", lockErr)
	}
	// 子进程退出（Wait 返回 ⇒ 进程终止、内核释放锁）后父进程可获取，无需轮询等待。
	stopLockHolder(t, hold)
	if lerr := LockNonBlocking(second); lerr != nil {
		t.Fatalf("子进程退出后父进程应能获得锁, got %v", lerr)
	}
	_ = Unlock(second)
}

// startLockHolder 在子进程里打开 path 并持有非阻塞排他锁，直到父进程调用 stopLockHolder。
//
// 用测试二进制自举（GO_WANT_LOCK_HOLDER=1 + -test.run 过滤），避免引入外部工具；
// 子进程在拿到锁后向 stdout 写 "locked" 作为就绪信号。
func startLockHolder(t *testing.T, path string) *lockHolder {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHolderHelper$")
	cmd.Env = append(os.Environ(), "GO_WANT_LOCK_HOLDER=1", "LOCK_HOLDER_PATH="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动锁持有子进程: %v", err)
	}
	h := &lockHolder{cmd: cmd, stdin: stdin, stdout: stdout}
	t.Cleanup(func() { h.stop() })
	return h
}

// lockHolder 是持锁子进程句柄。
type lockHolder struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	once   sync.Once
}

// waitForBusy 等子进程报告「已持有锁」。
func waitForBusy(t *testing.T, h *lockHolder) {
	t.Helper()
	buf := make([]byte, 16)
	done := make(chan struct{})
	var n int
	var err error
	go func() {
		n, err = h.stdout.Read(buf)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("等待子进程持锁就绪超时")
	}
	if err != nil || !strings.Contains(string(buf[:n]), "locked") {
		t.Fatalf("子进程未报告持锁就绪：n=%d err=%v", n, err)
	}
}

// stopLockHolder 让子进程释放锁并**等待其退出**（Wait 返回后内核已释放其持有的锁）。
func stopLockHolder(t *testing.T, h *lockHolder) {
	t.Helper()
	h.stop()
}

// stop 幂等地等待子进程退出。
func (h *lockHolder) stop() {
	h.once.Do(func() {
		_ = h.stdin.Close()
		_ = h.cmd.Wait()
	})
}

// TestLockHolderHelper 不是真实用例：仅在 GO_WANT_LOCK_HOLDER=1 时作为持锁子进程运行。
func TestLockHolderHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("GO_WANT_LOCK_HOLDER") != "1" {
		t.Skip("仅作为锁持有子进程使用")
	}
	f, err := os.OpenFile(os.Getenv("LOCK_HOLDER_PATH"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开: %v", err)
	}
	defer f.Close()
	if err := LockNonBlocking(f); err != nil {
		t.Fatalf("子进程加锁: %v", err)
	}
	fmt.Println("locked")
	var garbage [1]byte
	_, _ = os.Stdin.Read(garbage[:]) // 阻塞直到父进程关闭 stdin
	_ = Unlock(f)
}
