// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// cachedfs_dirty_on_error_test.go 锁定「缓存条目损坏可被对象级失效」（2026-12-03）。
//
// 背景（真机实测）：篡改缓存窗口密文 1 字节后 secretdata 解密失败 ⇒ 500 ⇒ 客户端失败。
// fail-closed 本身正确（**未返回坏数据**），但缺收尾：**缓存是加速层，其数据损坏应被
// 自动失效并回源重取**，否则该文件永久读失败（需人工清缓存）。
//
// 本测试只锁定缓存层的失效入口语义（对象级、不误伤同前缀其它对象）；
// 「何时调用」由卷层决定（它是唯一知道密文边界的地方）。

import (
	"path/filepath"
	"testing"
)

// newDirtyTestCache 构造带真实池的 CachedFS。
func newDirtyTestCache(t *testing.T) *CachedFS {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(t.TempDir(), "disk"), MaxBytes: 8 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	c := &CachedFS{opts: FSOptions{Volume: "v"}, sizeCache: newSizeCache(0)}
	c.Rebind(pool, nil)
	return c
}

// seedPart 在缓存里落一个窗口条目（测试夹具）。
func seedPart(t *testing.T, c *CachedFS, p string, win Part, data []byte) {
	t.Helper()
	ref := refWithPart(c.wholeRef(p), win)
	h, err := c.currentPool().BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite(%q): %v", p, err)
	}
	if _, werr := h.Write(data); werr != nil {
		t.Fatalf("Write(%q): %v", p, werr)
	}
	if cerr := h.Commit(int64(len(data)), StateClean); cerr != nil {
		t.Fatalf("Commit(%q): %v", p, cerr)
	}
}

// TestInvalidateObject_ClearsAllPartsOfObject 失效必须清掉该对象的**全部**窗口条目。
func TestInvalidateObject_ClearsAllPartsOfObject(t *testing.T) {
	t.Parallel()
	c := newDirtyTestCache(t)
	p := "owner/user/a.bin"
	wins := []Part{{Window: 0, Off: 0, End: 1 << 20}, {Window: 1, Off: 1 << 20, End: 2 << 20}}
	for _, w := range wins {
		seedPart(t, c, p, w, make([]byte, 1024))
	}
	if rc, ok := c.currentPool().OpenEntry(refWithPart(c.wholeRef(p), wins[0])); ok {
		_ = rc.Close()
	} else {
		t.Skip("夹具未落盘（池实现差异）")
	}
	if err := c.InvalidateObject(p); err != nil {
		t.Fatalf("InvalidateObject: %v", err)
	}
	for _, w := range wins {
		if rc, ok := c.currentPool().OpenEntry(refWithPart(c.wholeRef(p), w)); ok {
			_ = rc.Close()
			t.Fatal("失效后窗口仍命中（脏数据会继续被读到）")
		}
	}
}

// TestInvalidateObject_KeepsOtherObjects 失效**只**影响该对象。
func TestInvalidateObject_KeepsOtherObjects(t *testing.T) {
	t.Parallel()
	c := newDirtyTestCache(t)
	keep, drop := "owner/user/keep.bin", "owner/user/drop.bin"
	w := Part{Window: 0, Off: 0, End: 1 << 20}
	seedPart(t, c, keep, w, make([]byte, 512))
	seedPart(t, c, drop, w, make([]byte, 512))
	if err := c.InvalidateObject(drop); err != nil {
		t.Fatalf("InvalidateObject: %v", err)
	}
	rc, ok := c.currentPool().OpenEntry(refWithPart(c.wholeRef(keep), w))
	if !ok {
		t.Fatal("失效 drop 不应影响 keep（对象级语义）")
	}
	_ = rc.Close()
}
