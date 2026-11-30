// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache_test

// rebuild_layout_migration_unix_test.go 锁定 F2：**子目录不可读**时旧布局迁移/布局探测
// 都不得判定「完成」（否则写 layout=1 后下次启动会把该子树里的旧布局文件按孤儿删除）。
//
// 用 chmod 000 制造不可读子目录——Windows 上对非管理员无效，故只在非 Windows 平台运行
// （CI 的 Linux job 覆盖；Windows 本地跳过）。**root 忽略权限位**，以 root 运行时该用例
// 无法构造前置态 ⇒ 显式 Skip（容器内验证需 `--user` 非 root 运行）。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// requireNonRoot 在 root 下跳过用例：root 绕过权限位，chmod 000 无法构造「不可读子目录」
// 前置态（容器内验证需以 --user 非 root 运行）。
func requireNonRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root 忽略权限位，无法构造不可读子目录前置态（请以非 root 用户运行）")
	}
}

// TestRebuild_MigrationIncompleteWhenSubdirUnreadable 锁定迁移侧：layout=0 已知 + 子目录
// 不可读 ⇒ 保持 layout=0（迁移不算完成）。
func TestRebuild_MigrationIncompleteWhenSubdirUnreadable(t *testing.T) {
	t.Parallel()
	requireNonRoot(t)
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
	if cerr := os.Chmod(locked, 0o000); cerr != nil {
		t.Fatalf("Chmod: %v", cerr)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p.Close() })
	if rerr := p.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
	if layout, known := store.Layout(); !known || layout != 0 {
		t.Fatalf("子目录不可读时迁移不得判定完成（layout=%d known=%v）", layout, known)
	}
	// 解锁后再次重建（新池实例，避免 ErrAlreadyBuilt）⇒ 迁移完成。
	if cerr := os.Chmod(locked, 0o700); cerr != nil {
		t.Fatalf("Chmod(restore): %v", cerr)
	}
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	p2 := openPoolAt(t, statePath, reopened, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p2.Close() })
	if rerr := p2.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild(reopen): %v", rerr)
	}
	if layout, known := reopened.Layout(); !known || layout != 1 {
		t.Fatalf("可读后迁移应完成并写 layout=1，got layout=%d known=%v", layout, known)
	}
}

// TestRebuild_LayoutProbeIncompleteWhenSubdirUnreadable 锁定探测侧：清单损坏（布局不可判定）
// + 子目录不可读 ⇒ 不得认定「无旧布局候选」（保持 known=false / layout=0）。
func TestRebuild_LayoutProbeIncompleteWhenSubdirUnreadable(t *testing.T) {
	t.Parallel()
	requireNonRoot(t)
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	statePath := filepath.Join(base, "meta", "pool.json")
	store := openStoreOnCorruptManifest(t, statePath)
	writeDisk(t, disk0, "secret/o/user/a", "data")
	locked := filepath.Join(disk0, "secret")
	if cerr := os.Chmod(locked, 0o000); cerr != nil {
		t.Fatalf("Chmod: %v", cerr)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p.Close() })
	if rerr := p.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
	if layout, known := store.Layout(); known || layout != 0 {
		t.Fatalf("子目录不可读时探测不得判定完成（layout=%d known=%v）", layout, known)
	}
}
