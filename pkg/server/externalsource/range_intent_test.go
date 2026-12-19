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

type intentRangeFS struct {
	*syncpkg.LocalFS
	sizes   []int64
	intents []syncpkg.RangeIntent
}

func (f *intentRangeFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return "", 0, nil
}

func (f *intentRangeFS) OpenRangeRead(ctx context.Context, rel string, off, n int64) (io.ReadCloser, error) {
	f.sizes = append(f.sizes, n)
	if in, ok := syncpkg.RangeIntentFrom(ctx); ok {
		f.intents = append(f.intents, in)
	}
	return f.LocalFS.OpenRangeRead(ctx, rel, off, n)
}

// TestExternalSource_RangeIntentNormalizesAndClips 锁定 /download 单区间提示在外部源的落点：
//   - 显式 ≤4MiB 非顺序请求标记 ExactRead（供 cache/secretdata 禁止放大回填）；
//   - 相邻顺序提升（PromoteCache）不标记精确读（允许 Part 缓存）；
//   - 开放区间按文件大小补全长度；RangeSeeker 窗口裁剪到请求终点（1MiB = 256K+512K+256K）。
func TestExternalSource_RangeIntentNormalizesAndClips(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte{0x7D}, 4<<20)
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	if err := base.WriteFile(context.Background(), syncpkg.LogicalKey{}, "f.bin", bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fsys := &intentRangeFS{LocalFS: base}
	src := NewForTest(fsys, "f.bin", int64(len(data)), time.Now(), nil)

	readAt := func(ctx context.Context, off, n int64) []byte {
		t.Helper()
		rc, err := src.Open(ctx)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer rc.Close()
		if _, serr := rc.Seek(off, io.SeekStart); serr != nil {
			t.Fatalf("Seek(%d): %v", off, serr)
		}
		got := make([]byte, n)
		if _, rerr := io.ReadFull(rc, got); rerr != nil {
			t.Fatalf("ReadFull: %v", rerr)
		}
		if !bytes.Equal(got, data[off:off+n]) {
			t.Fatalf("内容不符 off=%d n=%d", off, n)
		}
		return got
	}

	// 显式 1MiB 冷请求：ExactRead=true；窗口按请求终点裁剪。
	fsys.sizes, fsys.intents = nil, nil
	ctx1 := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 1 << 20, Length: 1 << 20})
	readAt(ctx1, 1<<20, 1<<20)
	wantSizes := []int64{256 << 10, 512 << 10, 256 << 10}
	if len(fsys.sizes) != len(wantSizes) {
		t.Fatalf("窗口序列=%v，期望 %v", fsys.sizes, wantSizes)
	}
	for i := range wantSizes {
		if fsys.sizes[i] != wantSizes[i] {
			t.Fatalf("窗口 %d=%d，期望 %d（全序列 %v）", i, fsys.sizes[i], wantSizes[i], fsys.sizes)
		}
	}
	if len(fsys.intents) == 0 || !fsys.intents[0].ExactRead {
		t.Fatalf("≤4MiB 非顺序 intent 必须归一化为 ExactRead=true：%+v", fsys.intents)
	}

	// 顺序提升（PromoteCache=true）：不得标记 ExactRead（允许 CFS Part 缓存）。
	fsys.sizes, fsys.intents = nil, nil
	ctx2 := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 256 << 10, Length: 256 << 10, PromoteCache: true})
	readAt(ctx2, 256<<10, 256<<10)
	if len(fsys.intents) == 0 || fsys.intents[0].ExactRead || !fsys.intents[0].PromoteCache {
		t.Fatalf("顺序提升 intent 应保持 ExactRead=false/PromoteCache=true：%+v", fsys.intents)
	}

	// 开放区间：Open 按 size 补全长度的逻辑由 1MiB 级开放区间验证（Offset=3MiB 到 EOF）。
	fsys.sizes, fsys.intents = nil, nil
	ctx3 := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 3 << 20, Length: 0})
	readAt(ctx3, 3<<20, 1<<20)
	if len(fsys.intents) == 0 || !fsys.intents[0].ExactRead || fsys.intents[0].Length != 1<<20 {
		t.Fatalf("开放区间应归一化 Length=1MiB 且 ExactRead=true：%+v", fsys.intents)
	}
}

// TestExternalSource_OpenChunkRangeIntent 锁定 `/download/chunk` 路径的 RangeIntent：
// 固定按请求长度选窗，但同样经 normalizeRangeIntent：孤立 ≤4MiB 标 ExactRead，
// 相邻顺序提升（PromoteCache）解除精确读允许 CFS 回填。
func TestExternalSource_OpenChunkRangeIntent(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte{0x5E}, 4<<20)
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	if err := base.WriteFile(context.Background(), syncpkg.LogicalKey{}, "chunk.bin", bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fsys := &intentRangeFS{LocalFS: base}
	src := NewForTest(fsys, "chunk.bin", int64(len(data)), time.Now(), nil)
	readChunk := func(ctx context.Context, off, n int64) {
		t.Helper()
		rc, err := src.OpenChunk(ctx)
		if err != nil {
			t.Fatalf("OpenChunk: %v", err)
		}
		defer rc.Close()
		if _, serr := rc.Seek(off, io.SeekStart); serr != nil {
			t.Fatalf("Seek(%d): %v", off, serr)
		}
		got := make([]byte, n)
		if _, rerr := io.ReadFull(rc, got); rerr != nil {
			t.Fatalf("ReadFull: %v", rerr)
		}
		if !bytes.Equal(got, data[off:off+n]) {
			t.Fatalf("chunk 内容不符 off=%d n=%d", off, n)
		}
	}

	fsys.sizes, fsys.intents = nil, nil
	ctxIsolated := files.WithChunkReadLength(syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 0, Length: 64 << 10}), 64<<10)
	readChunk(ctxIsolated, 0, 64<<10)
	if len(fsys.sizes) != 1 || fsys.sizes[0] != 64<<10 {
		t.Fatalf("孤立 64KiB chunk 窗口=%v，应为 [64KiB]", fsys.sizes)
	}
	if len(fsys.intents) == 0 || !fsys.intents[0].ExactRead || fsys.intents[0].Length != 64<<10 {
		t.Fatalf("孤立 chunk 应归一化 ExactRead=true：%+v", fsys.intents)
	}

	fsys.sizes, fsys.intents = nil, nil
	ctxPromoted := files.WithChunkReadLength(syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 256 << 10, Length: 256 << 10, PromoteCache: true}), 256<<10)
	readChunk(ctxPromoted, 256<<10, 256<<10)
	if len(fsys.sizes) != 1 || fsys.sizes[0] != 256<<10 {
		t.Fatalf("顺序提升 256KiB chunk 窗口=%v，应为 [256KiB]", fsys.sizes)
	}
	if len(fsys.intents) == 0 || fsys.intents[0].ExactRead || !fsys.intents[0].PromoteCache {
		t.Fatalf("顺序提升 chunk 应保持 ExactRead=false/PromoteCache=true：%+v", fsys.intents)
	}

	// 默认 4MiB 整块 chunk：不标 ExactRead（允许正常缓存，保持整文件 --chunked 100% 缓存）。
	fsys.sizes, fsys.intents = nil, nil
	ctx4m := files.WithChunkReadLength(syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 0, Length: 4 << 20}), 4<<20)
	readChunk(ctx4m, 0, 4<<20)
	if len(fsys.sizes) != 1 || fsys.sizes[0] != 4<<20 {
		t.Fatalf("4MiB chunk 窗口=%v，应为 [4MiB]", fsys.sizes)
	}
	if len(fsys.intents) == 0 || fsys.intents[0].ExactRead {
		t.Fatalf("4MiB 整块 chunk 不应标 ExactRead：%+v", fsys.intents)
	}
}
