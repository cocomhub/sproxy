// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package leader

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestFileLock_BusyAndRelease(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "locks", "server.lock")
	first, err := AcquireFileLockNonBlocking(path)
	if err != nil {
		t.Fatalf("首次加锁应成功: %v", err)
	}
	second, serr := AcquireFileLockNonBlocking(path)
	if !errors.Is(serr, ErrFileLockBusy) {
		if second != nil {
			_ = second.Release()
		}
		t.Fatalf("并发第二次加锁应 ErrFileLockBusy，got %v", serr)
	}
	if rerr := first.Release(); rerr != nil {
		t.Fatalf("Release: %v", rerr)
	}
	if rerr := first.Release(); rerr != nil {
		t.Fatalf("重复 Release 应幂等: %v", rerr)
	}
	again, aerr := AcquireFileLockNonBlocking(path)
	if aerr != nil {
		t.Fatalf("释放后应可重新加锁: %v", aerr)
	}
	_ = again.Release()
}
