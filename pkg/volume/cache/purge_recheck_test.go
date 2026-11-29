// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// purge_recheck_test.go 钉住 Important-4：清空/失效的物理删除必须复核 size/mtime，
// 不得删掉「摘除记录之后、删文件之前」并发转正的同路径新文件。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestPrimePrefix_KeepsFileRewrittenAfterDetach 锁定 PurgePrefix 的物理删除复核：
// 记录摘除后同路径被写入新内容（大小/mtime 变化）⇒ 新文件必须保留。
//
// 复现方式：先用旧内容落一条条目并记录 size/mtime，然后**在物理文件上直接写入新内容
// 并刷新 mtime**（模拟并发写穿转正），再调用 PurgePrefix——记录被摘除，但删除前复核发现
// 物理事实已不是被摘除的那份，跳过删除。
func TestPrimePrefix_KeepsFileRewrittenAfterDetach(t *testing.T) {
	t.Parallel()
	pool := newCachePool(t, 1<<20)
	ref := wholeRef("alice/user/a.bin")
	storeEntryRef(t, pool, ref, []byte("old"), cache.StateClean)

	full := filepath.Join(pool.Root(0), filepath.FromSlash(ref.LocalName()))
	info, err := os.Stat(full)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	rec, ok := pool.Lookup(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	if rec.Size != info.Size() || rec.MTime != info.ModTime().UnixNano() {
		t.Fatalf("前置：记录与物理事实必须一致（size=%d/%d mtime=%d/%d）",
			rec.Size, info.Size(), rec.MTime, info.ModTime().UnixNano())
	}

	// 「摘除记录后、删文件前」的并发转正：同路径写入新内容（大小不同，mtime 刷新）。
	if werr := os.WriteFile(full, []byte("brand-new-content"), 0o600); werr != nil {
		t.Fatalf("WriteFile(new): %v", werr)
	}
	if _, _, _, perr := pool.PurgePrefix("v", "alice/user/a.bin", true); perr != nil {
		t.Fatalf("PurgePrefix: %v", perr)
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("PurgePrefix 必须摘除记录")
	}
	got, rerr := os.ReadFile(full)
	if rerr != nil {
		t.Fatalf("并发转正的新文件不得被删除：%v", rerr)
	}
	if string(got) != "brand-new-content" {
		t.Fatalf("新文件内容被破坏：%q", got)
	}
}

// TestInvalidatePrefix_KeepsFileRewrittenAfterDetach 锁定失效路径同样走复核（两个入口
// 共用同一删除实现）。
func TestInvalidatePrefix_KeepsFileRewrittenAfterDetach(t *testing.T) {
	t.Parallel()
	pool := newCachePool(t, 1<<20)
	ref := wholeRef("alice/user/a.bin")
	storeEntryRef(t, pool, ref, []byte("old"), cache.StateClean)
	full := filepath.Join(pool.Root(0), filepath.FromSlash(ref.LocalName()))
	if werr := os.WriteFile(full, []byte("replaced-by-new-writer"), 0o600); werr != nil {
		t.Fatalf("WriteFile(new): %v", werr)
	}
	if ierr := pool.InvalidatePrefix("v", "alice/user"); ierr != nil {
		t.Fatalf("InvalidatePrefix: %v", ierr)
	}
	got, rerr := os.ReadFile(full)
	if rerr != nil || string(got) != "replaced-by-new-writer" {
		t.Fatalf("失效不得删除并发转正的新文件：%q err=%v", got, rerr)
	}
}
