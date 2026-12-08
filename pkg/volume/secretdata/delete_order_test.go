// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"path"
	"sync"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// recordDeleteFS 记录底层 Delete 顺序（按路径）。
type recordDeleteFS struct {
	syncpkg.FS
	mu    sync.Mutex
	paths []string
}

func (r *recordDeleteFS) Delete(ctx context.Context, p string) error {
	r.mu.Lock()
	r.paths = append(r.paths, p)
	r.mu.Unlock()
	return r.FS.Delete(ctx, p)
}

func (r *recordDeleteFS) indexOf(p string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, got := range r.paths {
		if got == p {
			return i
		}
	}
	return -1
}

// TestDelete_DataBeforeMeta 锁定删除顺序：数据文件（分块/parity）先删，meta 最后删。
// 反向（meta 先删）时若数据删除失败会留下无 meta 的数据孤儿（用户 2026-12-08 裁定）。
func TestDelete_DataBeforeMeta(t *testing.T) {
	t.Parallel()
	inner := syncpkg.NewLocalFS(t.TempDir(), nil)
	fs := newFSSharedInner(t, inner)
	ctx := context.Background()
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.bin", bytes.NewReader(bytes.Repeat([]byte("x"), 300)), 300, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	e := fs.index["a.bin"]
	chunkPath := path.Join(e.dirSeg, e.meta.Chunks[0].FileName)
	metaPath := path.Join(e.dirSeg, e.metaName)
	rec := &recordDeleteFS{FS: inner}
	fs.inner = rec
	if err := fs.Delete(ctx, "a.bin"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	ci, mi := rec.indexOf(chunkPath), rec.indexOf(metaPath)
	if ci < 0 || mi < 0 {
		t.Fatalf("删除路径记录缺少分块/meta：chunk=%d meta=%d paths=%v", ci, mi, rec.paths)
	}
	if ci > mi {
		t.Fatalf("meta 删除必须最后：chunk@%d meta@%d", ci, mi)
	}
}
