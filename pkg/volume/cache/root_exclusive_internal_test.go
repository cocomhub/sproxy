// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package cache

// root_exclusive_internal_test.go 锁定启动期**独占校验**（P2-2 安全兜底）：盘根必须仅
// 服务账号可写。Windows/js 的读路径是 Lstat→Open（有检查后换链接的窗口），该窗口的
// 利用前提「不可信主体能写盘根」由此校验移除。权限位语义仅在 Unix 成立，故校验用例
// 只约束 Unix；Windows 的 DACL 校验由 root_exclusive_windows_test.go 单独覆盖。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestOpen_RejectsWorldWritableRoot 组权限可写的盘根必须被拒绝（整盘不可用，不阻断 Open）。
func TestOpen_RejectsWorldWritableRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "disk")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	store, err := OpenStore(filepath.Join(base, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, perr := Open(Config{
		Storages:  []Storage{{Index: 0, Root: root, MaxBytes: 1 << 20}},
		Store:     store,
		Watermark: 1,
	})
	if perr != nil {
		t.Fatalf("非独占盘根不得让 Open 失败（缓存不得阻断启动）：%v", perr)
	}
	t.Cleanup(func() { _ = p.Close() })
	if got := p.Root(0); got != "" {
		t.Fatalf("非独占盘根必须整盘禁用（Root=%q）", got)
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if _, werr := p.BeginWrite(ref, 1); werr == nil {
		t.Fatal("禁用盘不得接受写入")
	}
	if got := p.StorageUsage(); len(got) != 1 || !got[0].Unavailable {
		t.Fatalf("该盘应标记不可用：%+v", got)
	}
}

// TestOpen_AcceptsExclusiveRoot 0700 盘根正常可用（反向对照）。
func TestOpen_AcceptsExclusiveRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "disk")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	store, err := OpenStore(filepath.Join(base, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, perr := Open(Config{
		Storages:  []Storage{{Index: 0, Root: root, MaxBytes: 1 << 20}},
		Store:     store,
		Watermark: 1,
	})
	if perr != nil {
		t.Fatalf("Open: %v", perr)
	}
	t.Cleanup(func() { _ = p.Close() })
	if p.Root(0) == "" {
		t.Fatal("0700 盘根应可用")
	}
}
