// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import "testing"

// TestDeletingFenceRefCount 锁定并发删除栅栏引用计数：两个删除操作命中同一文件时，
// 先完成者清栅栏不得让读路径命中仍在被另一个操作删除的文件。
func TestDeletingFenceRefCount(t *testing.T) {
	t.Parallel()
	p := newTwoDiskPool(t)
	key := pinKey(EntryRef{Owner: "o", Volume: "v", Path: "user/a"})
	p.mu.Lock()
	p.markDeletingLocked(key)
	p.markDeletingLocked(key)
	p.clearDeletingLocked(key)
	remaining := p.deleting[key]
	p.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("第一个删除完成时栅栏计数=%d, want 1（仍有删除进行中）", remaining)
	}
	p.mu.Lock()
	p.clearDeletingLocked(key)
	_, exists := p.deleting[key]
	p.mu.Unlock()
	if exists {
		t.Fatal("最后一个删除完成后栅栏必须移除")
	}
}
