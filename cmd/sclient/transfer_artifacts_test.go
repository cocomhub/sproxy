// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestExpandUploadArgs_SkipsTransferArtifacts 锁定递归上传**静默跳过**本地传输残留：
// `.part`（未完成下载/上传的工作文件）与 meta 侧车（`*.spxmeta.json`）。
//
// 为什么重要：这些文件是本地状态，不是内容 —— 传上去就是卷里的垃圾（且 `.part` 可能是半截数据）。
func TestExpandUploadArgs_SkipsTransferArtifacts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p string) {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(sub, "a.bin"))
	write(filepath.Join(sub, "a.bin.part"))         // 下载残留
	write(filepath.Join(sub, "b.bin.spxmeta.json")) // meta 侧车（同目录）
	items, err := expandUploadArgs([]string{sub}, true)
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if len(items) != 1 || filepath.Base(items[0].local) != "a.bin" {
		t.Fatalf("只应保留真实内容文件，实际：%+v", items)
	}
}

// TestExpandUploadArgs_PartExplicitRejected 显式上传 `.part` ⇒ 报错并指路（不是静默跳过：
// 用户明确点了这个文件，静默忽略会让他以为传上去了）。
func TestExpandUploadArgs_PartExplicitRejected(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "x.bin.part")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := expandUploadArgs([]string{p}, false); err == nil {
		t.Fatal("显式上传 .part 应报错")
	}
}
