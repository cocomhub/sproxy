// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// empty_leftover_dir_test.go 钉住「**完全空**的子目录不是容器」（2026-12-04 真机）。
//
// 真机现象：内部凭据存储 `<storage_root>/pikpak-secrets/` 里有一个 2026-10-14 遗留的
// **空目录** `meta/`（0 条目）。容器树收集把它当成「容器」，但它没有任何目录 meta ⇒
// `decryptedDirs == 0` ⇒ 触发卷级 ERROR：
//   `secretdata: 卷非空但**无任何容器目录 meta 可解密** ⇒ …（读时会失败）`
// 事实是：**空目录不可能是容器**（新布局的空容器也含目录 meta 文件 ⇒ 非空）。
// ⇒ 收集阶段应跳过「0 条目目录」，避免把遗留空壳误报成「整卷密钥错误」。

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestDirContainers_SkipsCompletelyEmptyDirs 0 条目目录不得被当成容器。
func TestDirContainers_SkipsCompletelyEmptyDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inner := syncpkg.NewLocalFS(root, nil)
	s := &SecretdataFS{inner: inner, opts: Options{Algorithm: testAlgo}}

	// 遗留空目录（真机同形：`pikpak-secrets/meta/`，0 条目）。
	if err := os.MkdirAll(filepath.Join(root, "legacy-empty"), 0o755); err != nil {
		t.Fatalf("mkdir legacy-empty: %v", err)
	}
	// 正常容器：内含一个文件（不论是不是 meta，只要有条目就不算"完全空"）。
	realCtr := filepath.Join(root, "ctr-real")
	if err := os.MkdirAll(realCtr, 0o755); err != nil {
		t.Fatalf("mkdir ctr-real: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realCtr, "someblob"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write blob: %v", err)
	}
	rootEntries, err := inner.ListDir(context.Background(), "")
	if err != nil {
		t.Fatalf("ListDir root: %v", err)
	}
	got, cerr := s.dirContainers(context.Background(), rootEntries)
	if cerr != nil {
		t.Fatalf("dirContainers: %v", cerr)
	}
	for _, c := range got {
		if c == "legacy-empty" {
			t.Fatalf("完全空的目录不得被当成容器（会触发「整卷 meta 不可解密」误报）：%v", got)
		}
	}
	found := false
	for _, c := range got {
		if c == "ctr-real" {
			found = true
		}
	}
	if !found {
		t.Fatalf("有内容的目录必须仍被当作容器：%v", got)
	}
}

// TestDirContainers_DeterministicOrder 容器列表必须**稳定有序**（并发收集 + 重复容器选权威的依据）。
//
// 真机后果：两个「完全等价」的重复容器（同目录 meta / 同 dirID / 同 mtime）在权威比较全等时
// 按扫描顺序决胜 ⇒ 顺序随机会让每次启动选中的权威不同（读时好时坏）。
// 夹具直接给出**逆序**的 root 条目（绕过 ListDir 的天然有序）⇒ 未排序实现必然暴露。
func TestDirContainers_DeterministicOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inner := syncpkg.NewLocalFS(root, nil)
	s := &SecretdataFS{inner: inner, opts: Options{Algorithm: testAlgo}}

	names := []string{"aaa-ctr", "mmm-ctr", "zzz-ctr"}
	for _, name := range names {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "blob"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write blob: %v", err)
		}
	}
	// 逆序喂入（模拟并发收集的任意完成顺序）。
	reversed := []syncpkg.Entry{
		{Name: "zzz-ctr", IsDir: true},
		{Name: "mmm-ctr", IsDir: true},
		{Name: "aaa-ctr", IsDir: true},
	}
	got, cerr := s.dirContainers(context.Background(), reversed)
	if cerr != nil {
		t.Fatalf("dirContainers: %v", cerr)
	}
	if !slices.IsSorted(got) {
		t.Fatalf("容器列表必须有序（否则重复容器选权威会随扫描顺序漂移）：%v", got)
	}
	if got[0] != "aaa-ctr" || got[len(got)-1] != "zzz-ctr" {
		t.Fatalf("排序结果不符：%v", got)
	}
}
