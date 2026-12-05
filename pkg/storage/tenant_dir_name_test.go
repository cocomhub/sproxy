// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package storage

// tenant_dir_name_test.go 钉住「租户根目录判据」的单一事实源（2026-12-05）。
// 背景：`POST /api/volumes/refresh` 曾把保留功能桶当租户 ⇒ `创建租户失败 owner=meta`
// 误导 WARN；该判据现由 ListOwners 与 searchIndex 快照清理共用。

import "testing"

func TestIsTenantDirName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want bool
	}{
		{"ak-6c98ed25bcdc82096557df87c9c5ab07", true},
		{"anonymous", true}, // 匿名租户是**合法租户**（历史语义，非功能桶）
		{"meta", false},     // 保留功能桶（真机 WARN 的 owner）
		{"user", false},     // 保留功能桶
		{"__legacy", false}, // 遗留内部目录
		{".__gc", false},    // 魔法目录
		{".hidden", false},  // 隐藏目录
		{"bad/name", false}, // 非法段名
		{"", false},         // 空名
	}
	for _, c := range cases {
		if got := IsTenantDirName(c.name); got != c.want {
			t.Errorf("IsTenantDirName(%q)=%v want %v", c.name, got, c.want)
		}
	}
}
