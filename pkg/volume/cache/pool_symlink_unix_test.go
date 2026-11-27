// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestPool_LookupDoesNotFollowSymlink_Unix 在可创建符号链接的平台上锁定「Lookup 不跟随
// 符号链接」：缓存根内的条目路径被换成指向池外同内容文件的链接时不得命中（否则读路径
// 会越过缓存根，读到池外任意文件）。Windows 上建链接需特权，故本用例只在非 Windows 生效。
func TestPool_LookupDoesNotFollowSymlink_Unix(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/link"}
	writeEntry(t, p, ref, "payload")
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("payload"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Remove(full); err != nil {
		t.Fatalf("remove cached file: %v", err)
	}
	if err := os.Symlink(outside, full); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("Lookup must not follow a symlink out of the cache root")
	}
}
