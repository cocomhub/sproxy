// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"context"
	"testing"
)

// md5ListerFake 实现 MD5Lister（能力探测用例）。
type md5ListerFake struct {
	FS
	gotPath string
	entries []Entry
}

func (f *md5ListerFake) ListDirWithMD5(_ context.Context, relPath string) ([]Entry, error) {
	f.gotPath = relPath
	return f.entries, nil
}

// TestAssertMD5Lister 锁定可选能力探测：实现则命中、未实现则 ok=false（调用方回落）。
func TestAssertMD5Lister(t *testing.T) {
	t.Parallel()
	f := &md5ListerFake{entries: []Entry{{Name: "a", Size: 1}}}
	ml, ok := AssertMD5Lister(f)
	if !ok || ml == nil {
		t.Fatal("实现 MD5Lister 的对象应被 AssertMD5Lister 命中")
	}
	if out, err := ml.ListDirWithMD5(context.Background(), "dir"); err != nil || len(out) != 1 {
		t.Fatalf("ListDirWithMD5 调用异常: out=%v err=%v", out, err)
	}
	if f.gotPath != "dir" {
		t.Fatalf("路径应透传，got %q", f.gotPath)
	}

	if _, ok := AssertMD5Lister(NewLocalFS(t.TempDir(), nil)); ok {
		t.Fatal("未实现 MD5Lister 的 FS 不应被命中（调用方据此回落 ListDir）")
	}
}

// TestEntryChecksumUnreliableField 锁定新增字段的语义（摘要不可靠标记）：
// 该字段为 true 时，消费方不得把 Checksum 当权威值。
func TestEntryChecksumUnreliableField(t *testing.T) {
	t.Parallel()
	e := Entry{Checksum: "deadbeef", ChecksumType: "etag", ChecksumUnreliable: true}
	if !e.ChecksumUnreliable {
		t.Fatal("ChecksumUnreliable 应可读为 true")
	}
	// 零值语义：未标记 ⇒ false（只表达「未确认不可靠」，不表达「已确认可靠」）。
	if (Entry{}).ChecksumUnreliable {
		t.Fatal("零值应为 false")
	}
}

// TestEncryptedFS_ForwardsMD5Lister 锁定装饰器**必须转发**可选能力（R3）：
// 若 `EncryptedFS` 不转发 `ListDirWithMD5`，消费方在加密卷上会退回 `ListDir`
// （baidupcs 实测 41.8s vs 0.44s，慢 95 倍）。
func TestEncryptedFS_ForwardsMD5Lister(t *testing.T) {
	t.Parallel()
	inner := &md5ListerFake{entries: []Entry{{Name: "x", Size: 7}}}
	// 构造一个只用于能力探测的 EncryptedFS（不实际读写）。
	e := &EncryptedFS{inner: inner}
	got, err := e.ListDirWithMD5(context.Background(), "p")
	if err != nil {
		t.Fatalf("ListDirWithMD5: %v", err)
	}
	if len(got) != 1 || got[0].Name != "x" {
		t.Fatalf("应转发到内层 MD5Lister，实际 %+v", got)
	}
	if inner.gotPath != "p" {
		t.Fatalf("路径应透传，got %q", inner.gotPath)
	}
}
