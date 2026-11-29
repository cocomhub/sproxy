// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// pool_selfheal_internal_test.go 钉住记录级自愈的两条边界：
//
//   - C-4：`unverified` 的 ErrNotExist 自愈只在重建完成后允许（重建前/盘抖动时保留记录，
//     不连 salvage 线索一起丢弃）；
//   - C-5：`sameEntryRecord` 必须比较核对/补传会改写的字段（Rebuilt / LocalHash 等），
//     否则「刚被核对升 clean 的同 size/mtime/accessAt 记录」会被误删。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLookup_UnverifiedRecordKeptBeforeRebuild 锁定 C-4 负向分支：启动重建尚未完成时，
// 物理文件 ErrNotExist 不足以证明记录该被删除——unverified 记录必须原样保留（Lookup 与
// OpenEntry 同口径）。
func TestLookup_UnverifiedRecordKeptBeforeRebuild(t *testing.T) {
	t.Parallel()
	p, store, _, root := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "data")
	rec, ok := store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	rec.State = StateUnverified
	rec.Rebuilt = true
	if err := store.Put(rec); err != nil {
		t.Fatalf("Put(unverified): %v", err)
	}
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(ref.LocalName()))); err != nil {
		t.Fatalf("带外删除物理文件: %v", err)
	}

	if _, ok := p.Lookup(ref); ok {
		t.Fatal("物理文件缺失必须按未命中返回")
	}
	if _, still := store.Get(ref); !still {
		t.Fatal("重建完成前，unverified 记录不得被 ErrNotExist 自愈删除（salvage 线索）")
	}
	if rc, ok := p.OpenEntry(ref); ok {
		_ = rc.Close()
		t.Fatal("OpenEntry 同样必须按未命中返回")
	}
	if _, still := store.Get(ref); !still {
		t.Fatal("OpenEntry 也不得在重建完成前自愈删除 unverified 记录")
	}
}

// TestLookup_UnverifiedRecordForgottenAfterRebuild 锁定 C-4 正向分支：重建完成后，物理缺失
// 是确定事实（本地已无数据可供核对/补传），unverified 记录允许与 clean 同口径自愈移除。
func TestLookup_UnverifiedRecordForgottenAfterRebuild(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := store.Put(Entry{Owner: "o", Volume: "v", Path: ref.Path, Size: 1,
		State: StateUnverified, Storage: 0, Rebuilt: true}); err != nil {
		t.Fatalf("Put(unverified): %v", err)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("物理文件缺失必须按未命中返回")
	}
	if _, still := store.Get(ref); still {
		t.Fatal("重建完成后，物理缺失的 unverified 记录应自愈移除")
	}
}

// TestSameEntryRecord_ComparesVerificationFields 锁定 C-5：自愈删除前的同一性比较必须覆盖
// 核对/补传会改写的字段——仅比较 State/Storage/Size/MTime/AccessAt 存在「刚被核对升 clean
// 的同 size/mtime/accessAt 记录被误判为同一条」的理论窗口。
func TestSameEntryRecord_ComparesVerificationFields(t *testing.T) {
	t.Parallel()
	base := Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 7, MTime: 100, AccessAt: 200,
		State: StateUnverified, Storage: 0, Rebuilt: true, LocalHash: "abc",
		LastVerifyAt: 300, RemoteMTime: 400,
	}
	if !sameEntryRecord(base, base) {
		t.Fatal("完全相同记录必须判定为同一条")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Entry)
	}{
		{"Rebuilt 变化", func(e *Entry) { e.Rebuilt = false }},
		{"LocalHash 变化", func(e *Entry) { e.LocalHash = "def" }},
		{"LastVerifyAt 变化（核对升 clean）", func(e *Entry) { e.LastVerifyAt = 301 }},
		{"RemoteMTime 变化（记录远端基线）", func(e *Entry) { e.RemoteMTime = 401 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cur := base
			tc.mutate(&cur)
			if sameEntryRecord(cur, base) {
				t.Fatalf("%s 必须判定为「记录已被替换」，不得自愈删除", tc.name)
			}
		})
	}
}
