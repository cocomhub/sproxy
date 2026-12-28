// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"errors"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestDeleteEntry_ExactMatchOnly 锁定单条删除的**精确匹配**语义：
// 同前缀的兄弟条目（a/b 与 a/b2）不受影响，删除后物理文件消失、状态库无记录。
func TestDeleteEntry_ExactMatchOnly(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	refA := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a/b"}
	refB := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a/b2"}
	writeEntry(t, p, refA, "payload-a")
	writeEntry(t, p, refB, "payload-b")

	if _, err := p.DeleteEntry("ext", refA.Path, false); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	if _, ok := p.Entry(refA); ok {
		t.Fatal("a/b 应已删除")
	}
	if _, ok := p.Entry(refB); !ok {
		t.Fatal("a/b2 不应被前缀误删")
	}
	if _, ok := p.OpenEntry(refA); ok {
		t.Fatal("a/b 物理句柄不应再可打开")
	}
}

// TestDeleteEntry_ExactVolume 同 owner 同 path 在不同卷各有缓存条目时，单条删除只删指定卷，
// 不得因匹配条件漏掉 Volume 而误删另一卷的条目。
func TestDeleteEntry_ExactVolume(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	refA := cache.EntryRef{Owner: "alice", Volume: "volA", Path: "alice/user/same.bin"}
	refB := cache.EntryRef{Owner: "alice", Volume: "volB", Path: "alice/user/same.bin"}
	writeEntry(t, p, refA, "payload-a")
	writeEntry(t, p, refB, "payload-b")

	if _, err := p.DeleteEntry("volA", refA.Path, false); err != nil {
		t.Fatalf("DeleteEntry(volA): %v", err)
	}
	if _, ok := p.Entry(refA); ok {
		t.Fatal("volA 条目应删除")
	}
	if _, ok := p.Entry(refB); !ok {
		t.Fatal("volB 同 path 条目不得被误删")
	}
}

// TestDeleteEntry_AwaitingUploadNeedsForce 锁定 awaiting_upload 是唯一副本 ⇒ 默认拒绝、force 才删。
func TestDeleteEntry_AwaitingUploadNeedsForce(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/lo.bin"}
	h := beginWrite(t, p, ref, int64(len("only-copy")))
	if _, err := h.Write([]byte("only-copy")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(int64(len("only-copy")), cache.StateAwaitingUpload); err != nil {
		t.Fatalf("Commit(awaiting_upload): %v", err)
	}
	if _, err := p.DeleteEntry("ext", ref.Path, false); !errors.Is(err, cache.ErrAwaitingUploadPending) {
		t.Fatalf("DeleteEntry(awaiting_upload) = %v, want ErrAwaitingUploadPending", err)
	}
	if _, ok := p.Entry(ref); !ok {
		t.Fatal("拒绝后条目必须保留")
	}
	if _, err := p.DeleteEntry("ext", ref.Path, true); err != nil {
		t.Fatalf("DeleteEntry(force): %v", err)
	}
	if _, ok := p.Entry(ref); ok {
		t.Fatal("force 后条目应删除")
	}
}

// TestDeleteEntry_NotFound 锁定不存在时返回 ErrEntryNotFound（不伪造成功）。
func TestDeleteEntry_NotFound(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	if _, err := p.DeleteEntry("ext", "alice/user/missing.bin", false); !errors.Is(err, cache.ErrEntryNotFound) {
		t.Fatalf("DeleteEntry(missing) = %v, want ErrEntryNotFound", err)
	}
}

// TestReadEntryRange_ClampsAndEOF 锁定区间读取：正常区间、长度裁剪到剩余字节、
// offset 越界返回 io.EOF 且不返回字节。
func TestReadEntryRange_ClampsAndEOF(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/r.bin"}
	writeEntry(t, p, ref, "0123456789")

	got, size, err := p.ReadEntryRange(ref, 2, 4)
	if err != nil {
		t.Fatalf("ReadEntryRange: %v", err)
	}
	if string(got) != "2345" || size != 10 {
		t.Fatalf("range = %q size=%d, want %q size=10", got, size, "2345")
	}
	// 长度超出剩余 ⇒ 只返回剩余 3 字节（不补零、不报错）。
	got, _, err = p.ReadEntryRange(ref, 7, 100)
	if err != nil || string(got) != "789" {
		t.Fatalf("clamp = %q err=%v, want %q", got, err, "789")
	}
	// offset == size ⇒ io.EOF 且无字节。
	if _, _, err = p.ReadEntryRange(ref, 10, 4); !errors.Is(err, io.EOF) {
		t.Fatalf("offset=size err = %v, want io.EOF", err)
	}
	// 缺失条目 ⇒ ErrEntryNotFound。
	if _, _, err = p.ReadEntryRange(cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/none"}, 0, 4); !errors.Is(err, cache.ErrEntryNotFound) {
		t.Fatalf("missing err = %v, want ErrEntryNotFound", err)
	}
	// 非法参数。
	if _, _, err = p.ReadEntryRange(ref, -1, 4); !errors.Is(err, cache.ErrInvalidRef) {
		t.Fatalf("negative offset err = %v, want ErrInvalidRef", err)
	}
	if _, _, err = p.ReadEntryRange(ref, 0, 0); !errors.Is(err, cache.ErrInvalidRef) {
		t.Fatalf("zero length err = %v, want ErrInvalidRef", err)
	}
}

// TestPartAccessors_NilSafe 锁定窗口访问器：nil 返回 nil（整块条目），非 nil 返回副本值。
func TestPartAccessors_NilSafe(t *testing.T) {
	t.Parallel()
	var nilPart *cache.Part
	if nilPart.WindowIndex() != nil || nilPart.StartOffset() != nil || nilPart.StopOffset() != nil {
		t.Fatal("nil Part 的访问器必须返回 nil（整块条目无窗口区间）")
	}
	p := &cache.Part{Window: 3, Off: 12 << 20, End: 16 << 20}
	if w := p.WindowIndex(); w == nil || *w != 3 {
		t.Fatalf("WindowIndex = %v, want 3", w)
	}
	if off := p.StartOffset(); off == nil || *off != 12<<20 {
		t.Fatalf("StartOffset = %v", off)
	}
	if end := p.StopOffset(); end == nil || *end != 16<<20 {
		t.Fatalf("StopOffset = %v", end)
	}
}
