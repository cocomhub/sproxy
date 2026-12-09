// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func TestListAllEntries_FromIndex(t *testing.T) {
	t.Parallel()
	fs := newFSSharedInner(t, syncpkg.NewLocalFS(t.TempDir(), nil))
	ctx := context.Background()
	if err := fs.MakeDir(ctx, "dir"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "dir/a.bin", bytes.NewReader([]byte("abc")), 3, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, err := fs.ListAllEntries(ctx, "")
	if err != nil {
		t.Fatalf("ListAllEntries: %v", err)
	}
	var file, dir bool
	for _, e := range got {
		if e.Path == "dir/a.bin" && !e.IsDir && e.Size == 3 {
			file = true
		}
		if e.Path == "dir" && e.IsDir {
			dir = true
		}
	}
	if !file || !dir {
		t.Fatalf("索引条目缺失: file=%v dir=%v entries=%+v", file, dir, got)
	}
}

func TestListAllEntries_PrefixFilters(t *testing.T) {
	t.Parallel()
	fs := newFSSharedInner(t, syncpkg.NewLocalFS(t.TempDir(), nil))
	ctx := context.Background()
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.bin", bytes.NewReader([]byte("abc")), 3, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "other/b.bin", bytes.NewReader([]byte("abc")), 3, 0); err != nil {
		t.Fatal(err)
	}
	got, err := fs.ListAllEntries(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "a.bin" {
		t.Fatalf("prefix 过滤结果 = %+v", got)
	}
}
