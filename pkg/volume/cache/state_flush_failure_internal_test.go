// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_flush_failure_internal_test.go 钉住 C-6：失效/淘汰路径的 Flush 失败只返回错误，
// 内存记录已摘、物理文件已删，而磁盘快照仍含旧记录。崩溃后重建会按「记录在、物理不在」
// 移除幽灵记录（自愈）；本用例锁定**关键边界**：awaiting_upload 条目在该窗口内不得被误清——
// 它的物理文件仍在（未被本路径删除），重建必须原样保留它的补传依据。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestInvalidateFlushFailure_KeepsAwaitingUploadAcrossRebuild 锁定 C-6：失效路径的 Flush 失败后，
// 同一前缀下**未进入失效范围**的 awaiting_upload 条目在重建后仍存在（物理文件在、重建按物理
// 事实保留记录），不会因「快照陈旧」被当成幽灵清掉。
func TestInvalidateFlushFailure_KeepsAwaitingUploadAcrossRebuild(t *testing.T) {
	t.Parallel()
	p, store, statePath, root := newInternalRebuildPool(t, "v")
	cleanRef := EntryRef{Owner: "o", Volume: "v", Path: "o/user/clean"}
	localRef := EntryRef{Owner: "o", Volume: "v", Path: "o/user/keep"}
	writeInternalClean(t, p, cleanRef, "data")
	writeInternalState(t, p, localRef, "pending", StateAwaitingUpload)
	// 先保证状态库已落盘（clean + awaiting_upload 都在快照里）。
	if err := store.Flush(); err != nil {
		t.Fatalf("前置 Flush: %v", err)
	}

	// 让后续 Flush 失败：把 awaiting_upload 侧文件的位置换成目录（writeMainSnapshot 先写该文件，
	// rename 到目录必然失败），主清单/分片保持基线快照不动——这正是「记录已摘、磁盘快照仍含
	// 旧记录」的崩溃窗口形态。
	sidePath := store.localOnlyPath()
	savedSide, err := os.ReadFile(sidePath)
	if err != nil {
		t.Fatalf("读取 awaiting_upload 侧文件: %v", err)
	}
	if err := os.Remove(sidePath); err != nil {
		t.Fatalf("移除 awaiting_upload 侧文件: %v", err)
	}
	if err := os.Mkdir(sidePath, 0o700); err != nil {
		t.Fatalf("用目录占住 awaiting_upload 侧文件路径: %v", err)
	}

	removed, ierr := p.InvalidateCleanPrefix("v", "o/user/clean")
	if ierr == nil {
		t.Fatal("落盘失败必须被返回（记录已摘、快照仍含旧记录）")
	}
	if removed != 1 {
		t.Fatalf("clean 记录应已从内存摘除：removed=%d", removed)
	}
	if _, ok := store.Get(cleanRef); ok {
		t.Fatal("clean 记录应已从内存摘除")
	}
	if _, ok := store.Get(localRef); !ok {
		t.Fatal("前缀外的 awaiting_upload 不得被失效路径触碰")
	}

	// 恢复侧文件（模拟崩溃后重启看到的基线快照），再重新打开同一快照 + 同一盘执行重建。
	if err := os.Remove(sidePath); err != nil {
		t.Fatalf("移除侧文件占位目录: %v", err)
	}
	if err := os.WriteFile(sidePath, savedSide, 0o600); err != nil {
		t.Fatalf("恢复 awaiting_upload 侧文件: %v", err)
	}
	restarted, rerr := OpenStore(statePath)
	if rerr != nil {
		t.Fatalf("重启 OpenStore: %v", rerr)
	}
	if _, ok := restarted.Get(localRef); !ok {
		t.Fatal("快照仍应含 awaiting_upload（本路径不删它）")
	}
	p2, oerr := Open(Config{
		Storages:      []Storage{{Index: 0, Root: root, MaxBytes: 1 << 20}},
		Store:         restarted,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if oerr != nil {
		t.Fatalf("重启 Open: %v", oerr)
	}
	t.Cleanup(func() { _ = p2.Close() })
	if rberr := p2.Rebuild(); rberr != nil {
		t.Fatalf("重启 Rebuild: %v", rberr)
	}
	rec, ok := restarted.Get(localRef)
	if !ok || rec.State != StateAwaitingUpload {
		t.Fatalf("重建后 awaiting_upload 必须仍然存在（补传依据不得丢失）：%+v ok=%v", rec, ok)
	}
	if _, lerr := os.Lstat(filepath.Join(root, filepath.FromSlash(localRef.LocalName()))); lerr != nil {
		t.Fatalf("awaiting_upload 物理文件必须仍在: %v", lerr)
	}
	// clean 的物理文件已被失效路径删除 ⇒ 重建把幽灵记录清掉（自愈），不会留下孤儿。
	if _, ok := restarted.Get(cleanRef); ok {
		t.Fatal("物理已删的 clean 记录应由重建自愈移除")
	}
	// 崩溃窗口的边界（C-6）：失效路径在 Flush 失败后**不**回滚内存摘除，因此重建前内存与
	// 磁盘快照可能短暂不一致；重建按物理事实收敛，不会把「物理仍在的 awaiting_upload」误清。
	if _, ok := store.Get(localRef); !ok {
		t.Fatal("原池内存中 awaiting_upload 始终保留（失效只作用于命中的 clean）")
	}
}
