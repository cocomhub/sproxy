// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/leader"
)

func TestAcquireServerProcessLock_BusyUsesStorageInternalDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first, err := acquireServerProcessLock(root)
	if err != nil {
		t.Fatalf("首次获取锁失败: %v", err)
	}
	if got, want := serverProcessLockPath(root), filepath.Join(root, ".__locks", "server.lock"); got != want {
		t.Fatalf("锁路径应位于 storage_root/.__locks: %s", got)
	}
	if _, aerr := acquireServerProcessLock(root); !errors.Is(aerr, leader.ErrFileLockBusy) {
		t.Fatalf("同存储根二次获取应 ErrFileLockBusy，got %v", aerr)
	}
	if rerr := first.Release(); rerr != nil {
		t.Fatal(rerr)
	}
	again, err := acquireServerProcessLock(root)
	if err != nil {
		t.Fatalf("释放后应可重新获取: %v", err)
	}
	_ = again.Release()
}
