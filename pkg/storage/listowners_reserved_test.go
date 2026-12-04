// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package storage

// listowners_reserved_test.go 钉住「租户枚举不得把保留功能桶当租户」（2026-12-04 真机）。
//
// 现象：每次启动 3 条 `创建租户失败（fail-closed） owner=meta`——
// `ListOwners` 把卷根下的 `meta/`（保留功能桶）当作租户目录返回，消费方（sync/cloud 恢复）
// 逐个 `OpenTenant` ⇒ `NewTenant` 拒绝保留名 ⇒ 产生误导性 WARN（真机 3 条/启动）。

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestListOwners_SkipsReservedBucketDirs 保留功能桶名不得出现在租户列表里。
func TestListOwners_SkipsReservedBucketDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// 真实租户 + 全部保留功能桶 + 内部目录混合。
	// 注意 `anonymous` 是**合法租户**（未认证请求的默认租户 `AnonymousOwner`），必须保留。
	names := append([]string{"alice", AnonymousOwner, ".hidden", "__legacy"}, ReservedBucketNames()...)
	for _, name := range names {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "not-a-dir"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	r, err := OpenRoot(root)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	got := ListOwners(r)
	want := []string{"alice", AnonymousOwner}
	if !slices.Equal(got, want) {
		t.Fatalf("ListOwners = %v, want %v（保留桶/隐藏目录必须跳过；anonymous 是合法租户）", got, want)
	}
	for _, reserved := range ReservedBucketNames() {
		if slices.Contains(got, reserved) {
			t.Fatalf("保留功能桶 %q 不得被当成租户（会让消费方 OpenTenant 失败并刷 WARN）", reserved)
		}
	}
}
