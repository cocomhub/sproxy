// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// chunkWindowFS 记录底层 OpenRangeRead 的请求长度，并实现 meta.ChecksumProvider，
// 使 OpenChunk 走分块读取源分支（与 secretdata/trusted 一致）。
type chunkWindowFS struct {
	*syncpkg.LocalFS
	sizes []int64
}

func (f *chunkWindowFS) OpenRangeRead(ctx context.Context, rel string, off, n int64) (io.ReadCloser, error) {
	f.sizes = append(f.sizes, n)
	return f.LocalFS.OpenRangeRead(ctx, rel, off, n)
}

func (f *chunkWindowFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return "", 0, nil
}

// TestDownloadSeeker_SmallRangeUsesSmallWindow 锁定：
//   - /download（Open，自适应 RangeSeeker）小范围读首窗 256KiB（不再直接 4MiB）；
//   - /download/chunk 携带请求长度 64KiB 时 OpenChunk 窗口=64KiB（不再固定 4MiB）；
//   - 未携带长度时 OpenChunk 保持固定 4MiB 窗口（零回归）。
func TestDownloadSeeker_SmallRangeUsesSmallWindow(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte{0x6B}, 2<<20)
	dir := t.TempDir()
	base := syncpkg.NewLocalFS(dir, nil)
	if err := base.WriteFile(context.Background(), syncpkg.LogicalKey{}, "f.bin", bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fsys := &chunkWindowFS{LocalFS: base}
	src := NewForTest(fsys, "f.bin", int64(len(data)), time.Now(), nil)

	readAt := func(rc files.SeekReadCloser, off, n int64) []byte {
		t.Helper()
		defer rc.Close()
		if _, err := rc.Seek(off, io.SeekStart); err != nil {
			t.Fatalf("Seek(%d): %v", off, err)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(rc, buf); err != nil {
			t.Fatalf("ReadFull: %v", err)
		}
		if !bytes.Equal(buf, data[off:off+n]) {
			t.Fatalf("内容不符 off=%d n=%d", off, n)
		}
		return buf
	}

	// Open（/download）：自适应首窗 256KiB。
	rcOpen, err := src.Open(context.Background())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	fsys.sizes = nil
	readAt(rcOpen, 1<<20, 64<<10)
	if len(fsys.sizes) != 1 || fsys.sizes[0] != 256<<10 {
		t.Fatalf("Open 小范围读应只开 256KiB 首窗：sizes=%v", fsys.sizes)
	}

	// OpenChunk + 请求长度 64KiB：窗口=64KiB。
	fsys.sizes = nil
	rcChunk, err := src.OpenChunk(files.WithChunkReadLength(context.Background(), 64<<10))
	if err != nil {
		t.Fatalf("OpenChunk(hint): %v", err)
	}
	readAt(rcChunk, 1<<20, 64<<10)
	if len(fsys.sizes) != 1 || fsys.sizes[0] != 64<<10 {
		t.Fatalf("OpenChunk 带 64KiB 长度提示应使用 64KiB 窗口：sizes=%v", fsys.sizes)
	}

	// OpenChunk 无长度提示：保持固定 4MiB（此处文件 2MiB，窗口裁剪到 size-off）。
	fsys.sizes = nil
	rcLegacy, err := src.OpenChunk(context.Background())
	if err != nil {
		t.Fatalf("OpenChunk(no hint): %v", err)
	}
	readAt(rcLegacy, 0, 64<<10)
	if len(fsys.sizes) != 1 || fsys.sizes[0] != int64(len(data)) {
		t.Fatalf("OpenChunk 无提示应保持固定大窗口（裁剪到文件大小 %d）：sizes=%v", len(data), fsys.sizes)
	}
}
