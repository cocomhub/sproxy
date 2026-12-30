// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"testing"
)

// TestMultipartComplete_RenameFailureKeepsPartsAndRetries 锁定「失败不变量」：
// 目标原子替换失败时 parts 必须保留（记账也保留），排除故障后可直接重试 complete。
// 旧实现边拷贝边删 part ⇒ rename 失败后 part 已被删除，重试只剩「part 1 缺失」。
func TestMultipartComplete_RenameFailureKeepsPartsAndRetries(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "dir/EXAMPLE-mp.bin"
	uploadID := f.initiate(key)
	data := []byte("part-one-")
	if rec := f.putPart(key, uploadID, 1, data); rec.Code != http.StatusOK {
		t.Fatalf("part1 = %d body=%q", rec.Code, rec.Body.String())
	}
	// 用同名文件占住目标父目录："dir" 是文件 ⇒ AtomicRename 到 dir/EXAMPLE-mp.bin 必失败。
	f.writeUserFile("dir", []byte("blocker"))
	before := f.chunks().Usage()
	bad := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: md5Hex(data)}})
	if bad.Code != http.StatusInternalServerError {
		t.Fatalf("目标替换失败 complete = %d want 500 body=%q", bad.Code, bad.Body.String())
	}
	if !f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("rename 失败不得删除 part1（否则故障排除后无法重试 complete）")
	}
	if got := f.chunks().Usage(); got != before {
		t.Fatalf("失败后 chunk 记账=%d want %d（parts 保留则记账保留）", got, before)
	}
	if _, _, err := ReadMultipartMeta(f.root, uploadID); err != nil {
		t.Fatalf("失败后会话 meta 应保留: %v", err)
	}
	if err := f.root.Remove("user/dir"); err != nil {
		t.Fatalf("移除占位文件: %v", err)
	}
	ok := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: md5Hex(data)}})
	if ok.Code != http.StatusOK {
		t.Fatalf("排除故障后重试 complete = %d body=%q", ok.Code, ok.Body.String())
	}
	if got := f.readUserFile(t, key); got != "part-one-" {
		t.Fatalf("目标内容=%q", got)
	}
	if got := f.chunks().Usage(); got != 0 {
		t.Fatalf("完成后 chunk 记账=%d want 0", got)
	}
}

// TestMultipartComplete_RemovesPartETagSidecars 成功 complete 后必须清理 part ETag sidecar：
// 旧实现只删 part 与会话 meta，`s3etag-<id>-<N>` 永久残留（meta 已删，孤儿清扫也找不到）。
func TestMultipartComplete_RemovesPartETagSidecars(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "EXAMPLE-mp.bin"
	uploadID := f.initiate(key)
	var parts []CompletePart
	for i, data := range [][]byte{[]byte("part-one-"), []byte("part-two")} {
		num := i + 1
		if rec := f.putPart(key, uploadID, num, data); rec.Code != http.StatusOK {
			t.Fatalf("part%d = %d body=%q", num, rec.Code, rec.Body.String())
		}
		parts = append(parts, CompletePart{PartNumber: num, ETag: md5Hex(data)})
	}
	if rec := f.complete(key, uploadID, parts); rec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%q", rec.Code, rec.Body.String())
	}
	for _, num := range []string{"1", "2"} {
		if f.exists(MultipartPartETagRel(uploadID, num)) {
			t.Fatalf("完成会话后 ETag sidecar 仍残留（part %s）", num)
		}
	}
	if _, _, err := ReadMultipartMeta(f.root, uploadID); err == nil {
		t.Fatal("完成后会话 meta 应已删除")
	}
}
