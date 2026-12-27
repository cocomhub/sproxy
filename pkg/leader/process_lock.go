// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package leader

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrFileLockBusy 表示进程级文件锁已被其它进程持有。
var ErrFileLockBusy = errors.New("leader: file lock busy")

// FileLock 是进程生命周期的跨平台排他文件锁（Unix flock / Windows LockFileEx）。
// 与 LeaderElector 不同：不含租约语义，仅提供打开/非阻塞排他/继承接管/关闭释放。
type FileLock struct {
	f    *os.File
	path string
}

// AcquireFileLockNonBlocking 打开 path 并非阻塞获取排他锁；已被占用返回包装 ErrFileLockBusy 的错误。
func AcquireFileLockNonBlocking(path string) (*FileLock, error) {
	if path == "" {
		return nil, errors.New("leader: 文件锁 path 不能为空")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("leader: 创建锁目录失败: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("leader: 打开锁文件失败: %w", err)
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, errWouldBlock) {
			return nil, fmt.Errorf("%w: %s", ErrFileLockBusy, path)
		}
		return nil, fmt.Errorf("leader: 加锁失败: %w", err)
	}
	return &FileLock{f: f, path: path}, nil
}

// AdoptFileLock 接管继承自父进程的锁 fd（优雅重启）：不重新加锁，仅校验与 path 为同一文件。
// 继承的 open file description 已持有锁；Release 只关闭本端 fd，父进程退出后锁仍保持。
func AdoptFileLock(fd int, path string) (*FileLock, error) {
	if fd < 0 || path == "" {
		return nil, errors.New("leader: 继承锁 fd/path 非法")
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		return nil, fmt.Errorf("leader: 无效继承锁 fd %d", fd)
	}
	fi, ferr := f.Stat()
	if ferr != nil {
		_ = f.Close()
		return nil, fmt.Errorf("leader: stat 继承锁 fd 失败: %w", ferr)
	}
	pi, serr := os.Stat(path)
	if serr != nil {
		_ = f.Close()
		return nil, fmt.Errorf("leader: stat 锁路径 %q 失败: %w", path, serr)
	}
	if !os.SameFile(fi, pi) {
		_ = f.Close()
		return nil, fmt.Errorf("leader: 继承锁 fd 与路径 %q 不是同一文件", path)
	}
	return &FileLock{f: f, path: path}, nil
}

// File 返回底层锁文件（供优雅重启经 ExtraFiles 继承）；已释放时返回 nil。
func (l *FileLock) File() *os.File {
	if l == nil {
		return nil
	}
	return l.f
}

// Path 返回锁文件路径。
func (l *FileLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release 关闭本端 fd（最后一个引用关闭后内核自动释放锁；幂等）。
// 注意不主动 LOCK_UN：优雅重启子进程可能仍持有同一锁的继承 fd。
func (l *FileLock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	if err := f.Close(); err != nil {
		return fmt.Errorf("leader: 关闭锁文件失败: %w", err)
	}
	return nil
}
