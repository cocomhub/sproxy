// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// cachedfs_boundary_test.go —— 锁定 **4 MiB 对齐窗口的跨边界行为**（任务 16 审查 I-4 的裁决）。
//
// 背景：`CachedFS.OpenRangeRead` 以 4 MiB 对齐窗口为落盘/回源单位（设计 §8.2）。secretdata
// 的分块 blob 形如 `[128B 轮数][8B 长度][32B salt][boot…][数据段…]`：有效密文起点不在 4 MiB
// 边界上（约 +168B），且整块 blob 通常略超 4 MiB ⇒ 读整块时最后约 168B 落在**下一个对齐窗口**。
//
// 实测（本测试锁定，与审查前提的「≈2× 字节放大」不同）：跨边界只多一次回源请求，
// **字节只多尾段**（`winEnd = min(win.End, fileSize)` 已把对齐窗口裁到文件末尾）
// ⇒ 放大体现为「每个跨边界块 +1 次 Range 往返 + 尾段字节」，而不是 2 倍字节。
//
// 裁决（用户 2026-11-16 审查）：**接受该放大**——secretdata 自身窗口（blocklet 对齐）与目标卷
// 缓存（4 MiB 对齐）是两套粒度，统一为一份落盘必须取其一；为了不重复存储，目标卷缓存开启时
// secretdata 不再单独落盘（见 cmd/sproxy/secret_cache_pool.go 的 legacyWindowPoolName）。
// 本测试用**确定性次数/字节**锁住这条边界，防止未来静默恶化（例如窗口调小、对齐改变、
// 或裁剪逻辑被去掉导致真的整窗回源）。
//
// 许可边界：缓存条目路径必须是 `<owner>/<user 桶>/...`（内置策略），因此这里用
// `u/user/blob` 形态的路径，与 secretdata blob 的实际字节布局同构（长度 + 起点偏移）。

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// boundaryProbeFS 记录底层 Range 读的次数/字节（测试夹具）。
type boundaryProbeFS struct {
	*syncpkg.LocalFS
	calls int
	bytes int
}

func (f *boundaryProbeFS) OpenRangeRead(ctx context.Context, p string, off, size int64) (io.ReadCloser, error) {
	f.calls++
	rc, err := f.LocalFS.OpenRangeRead(ctx, p, off, size)
	if err != nil {
		return nil, err
	}
	return &boundaryCountingReader{ReadCloser: rc, f: f}, nil
}

type boundaryCountingReader struct {
	io.ReadCloser
	f *boundaryProbeFS
}

func (r *boundaryCountingReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.f.bytes += n
	return n, err
}

// newBoundaryEnv 构造「CachedFS + 计数底层 + 某长度的文件」，并写入 size 字节（直写底层，
// 不走缓存 ⇒ 读路径必然冷）。
func newBoundaryEnv(t *testing.T, size int64) (*CachedFS, *boundaryProbeFS) {
	t.Helper()
	probe := &boundaryProbeFS{LocalFS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := Open(Config{
		Storages: []Storage{{Index: 0, Root: filepath.Join(dir, "disk")}},
		Store:    store,
		Volumes:  []string{"v"},
	})
	if err != nil {
		t.Fatalf("cache.Open: %v", err)
	}
	if rerr := pool.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
	t.Cleanup(func() { _ = pool.Close() })
	cfs, err := NewCachedFS(probe, pool, FSOptions{Volume: "v"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	// 直写底层（绕开缓存写穿），随后读路径必然冷。
	if werr := probe.WriteFile(context.Background(), syncpkg.LogicalKey{}, "u/user/blob",
		zeroReader(size), size, 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	return cfs, probe
}

// zeroReader 返回 n 字节零流（测试内容无意义）。
func zeroReader(n int64) io.Reader { return io.LimitReader(zeroSource{}, n) }

type zeroSource struct{}

func (zeroSource) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// readAllRanges 通过 CachedFS 依次读 [0, size) 的 256KiB 窗口（与 secretdata 的窗口读同形态）。
func readAllRanges(t *testing.T, cfs *CachedFS, size int64) {
	t.Helper()
	const win = int64(256 << 10)
	for off := int64(0); off < size; off += win {
		n := min(win, size-off)
		rc, err := cfs.OpenRangeRead(context.Background(), "u/user/blob", off, n)
		if err != nil {
			t.Fatalf("OpenRangeRead(%d,%d): %v", off, n, err)
		}
		if _, rerr := io.Copy(io.Discard, rc); rerr != nil {
			t.Fatalf("Copy(%d): %v", off, rerr)
		}
		_ = rc.Close()
	}
}

// TestCachedFS_Cross4MiBBoundaryOverfetch 锁定跨 4 MiB 边界的成本：恰好 4 MiB 的文件只回源
// 一个对齐窗口；4 MiB+168B（模拟 secretdata 块头的偏移）会**多一次**回源请求，
// 但字节只多尾段（对齐窗口已按文件大小裁剪 ⇒ **没有字节放大**）。
func TestCachedFS_Cross4MiBBoundaryOverfetch(t *testing.T) {
	t.Parallel()
	const windowSize = int64(4 << 20)

	t.Run("exactly-aligned-no-extra-window", func(t *testing.T) {
		t.Parallel()
		size := windowSize
		cfs, probe := newBoundaryEnv(t, size)
		readAllRanges(t, cfs, size)
		if probe.calls != 1 || int64(probe.bytes) != windowSize {
			t.Fatalf("恰好 4MiB 应只回源 1 个对齐窗口：calls=%d bytes=%d want 1/%d",
				probe.calls, probe.bytes, windowSize)
		}
	})

	t.Run("tail-crosses-boundary-doubles-bytes", func(t *testing.T) {
		t.Parallel()
		// secretdata 块 blob 的实际形态：有效区间起点 ≈ +168B、整体略超 4 MiB。
		size := windowSize + 168
		cfs, probe := newBoundaryEnv(t, size)
		readAllRanges(t, cfs, size)
		if probe.calls != 2 {
			t.Fatalf("跨边界应回源 2 次（首个对齐窗口 + 尾段窗口）：calls=%d（bytes=%d）",
				probe.calls, probe.bytes)
		}
		// 字节放大 = 0：尾段窗口被 `min(win.End, fileSize)` 裁到文件末尾，只取缺失的 168B。
		// 若这里变大（例如裁剪被去掉、变成整 4MiB 回源），说明窗口策略退化，必须当场红。
		if int64(probe.bytes) != size {
			t.Fatalf("跨边界回源字节=%d，want=%d（应只有请求字节，无整窗放大）", probe.bytes, size)
		}
		if extra := int64(probe.bytes) - size; extra != 0 {
			t.Fatalf("字节放大=%d，want=0（放大只体现在请求次数，不体现在字节）", extra)
		}
	})
}
