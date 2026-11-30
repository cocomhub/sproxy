// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache_test

// rebuild_layout_migration_unix_test.go 锁定 F2：**子目录不可读**时旧布局迁移/布局探测
// 都不得判定「完成」（否则写 layout=1 后下次启动会把该子树里的旧布局文件按孤儿删除）。
//
// 用 chmod 000 制造不可读子目录——Windows 上对非管理员无效，故只在非 Windows 平台运行
// （CI 的 Linux job 覆盖；Windows 本地跳过）。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestRebuild_MigrationIncompleteWhenSubdirUnreadable 锁定迁移侧：layout=0 已知 + 子目录
// 不可读 ⇒ 保持 layout=0（迁移不算完成）。
func TestRebuild_MigrationIncompleteWhenSubdirUnreadable(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	statePath := filepath.Join(base, "meta", "pool.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	store.SetLayout(0)
	// 旧布局文件放在不可读子目录里（根可读、子目录不可读）。
	writeDisk(t, disk0, "secret/o/user/a", "data")
	locked := filepath.Join(disk0, "secret")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p.Close() })
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if layout, known := store.Layout(); !known || layout != 0 {
		t.Fatalf("子目录不可读时迁移不得判定完成（layout=%d known=%v）", layout, known)
	}
	// 解锁后再次重建（新池实例，避免 ErrAlreadyBuilt）⇒ 迁移完成。
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatalf("Chmod(restore): %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	p2 := openPoolAt(t, statePath, reopened, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p2.Close() })
	if err := p2.Rebuild(); err != nil {
		t.Fatalf("Rebuild(reopen): %v", err)
	}
	if layout, known := reopened.Layout(); !known || layout != 1 {
		t.Fatalf("可读后迁移应完成并写 layout=1，got layout=%d known=%v", layout, known)
	}
}

// TestRebuild_LayoutProbeIncompleteWhenSubdirUnreadable 锁定探测侧：清单损坏（布局不可判定）
// + 子目录不可读 ⇒ 不得认定「无旧布局候选」（保持 known=false / layout=0）。
func TestRebuild_LayoutProbeIncompleteWhenSubdirUnreadable(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	statePath := filepath.Join(base, "meta", "pool.json")
	store := openStoreOnCorruptManifest(t, statePath)
	writeDisk(t, disk0, "secret/o/user/a", "data")
	locked := filepath.Join(disk0, "secret")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p.Close() })
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if layout, known := store.Layout(); known || layout != 0 {
		t.Fatalf("子目录不可读时探测不得判定完成（layout=%d known=%v）", layout, known)
	}
}
