// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// stage_pool_bench_test.go —— 窗口缓存（缓存池 Part 条目）的**远端成本基准**（任务 16）。
//
// 为什么需要它（任务 16 审查 I-1）：迁移前的「基线 vs 新方案」数字曾来自一次性临时用例，
// 仓库里无法复跑；且只重复读同一窗口掩盖了「随机 seek 到别的窗口」的差异（`alignSpanToWindow`
// 删除后，旧 span 磁盘缓存不再对齐 4MiB 区间）。本文件把两个场景固化成可复跑基准：
//
//	场景 A：一块内 16 个 256KiB **blocklet 段**顺序读三遍（pass1 冷、pass2/pass3 热）；
//	场景 B：顺序读完后按逆序冷 seek 到另一块的每个 256KiB blocklet（各读 1 次）。
//
// 读粒度是「客户端 256KiB 段」而不是缓存窗口：一块 4MiB / 256KiB blocklet = 16 段，而缓存窗口
// 由 `planCacheWindows` 按 ≤4MiB 聚合（本夹具为 15 段 + 尾段 1 段 = 2 个参与读的窗口）。
// 因此一个 pass 只触发 **2 次缓存窗口下载**（实测：win0 15 段 ≈3,933,xxx B + win1 1 段
// ≈262,2xx B），不是 16 次——这正是「窗口聚合」的收益，也是本基准要固定的事实。
// 写侧 meta 里另有 1 个 1306B、不含 blocklet 的窗口（不参与任何读，不计入）。
//
// 每个 pass 单独输出底层 `OpenRangeRead` 的**次数/字节**（`range_calls`/`range_bytes`，
// 该 pass 的合计，不是每 op 均值）；benchmark 主体的 `range_calls_per_op`/`range_bytes_per_op`
// 是**累计值除以 b.N** 的每 op 均值。
//
// 基线对照方法：把本文件拷到 `79b381a7e` 的 worktree，并把 `newBenchEnv` 的池注入改成
// `Options{SpanCacheDir: dir}`（旧实现没有 `CachePool`），其余负载不变即可得到同口径旧数字。
//
// 夹具关闭两处后台噪声（使「每 pass 计数」可复现）：块明文 L1（-1）与动态前瞻（`ahead=nil`）。

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// benchProbeFS 记录底层 Range 读次数/字节（基准夹具；单一 goroutine 顺序使用）。
type benchProbeFS struct {
	*syncpkg.LocalFS
	rangeCalls int
	rangeBytes int
}

func (f *benchProbeFS) OpenRangeRead(ctx context.Context, p string, off, size int64) (io.ReadCloser, error) {
	f.rangeCalls++
	rc, err := f.LocalFS.OpenRangeRead(ctx, p, off, size)
	if err != nil {
		return nil, err
	}
	return &benchCountingReader{ReadCloser: rc, f: f}, nil
}

type benchCountingReader struct {
	io.ReadCloser
	f *benchProbeFS
}

func (r *benchCountingReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.f.rangeBytes += n
	return n, err
}

// benchEnv 是场景夹具：文件（4 块 × 4MiB）+ 窗口缓存（池 Part 条目）+ 计数底层。
type benchEnv struct {
	fs    *SecretdataFS
	probe *benchProbeFS
	// block0/block1 是第 0/1 块**每个 256KiB blocklet** 的明文读起点（升序）。
	// 每段读一次 ⇒ 一块 16 次读，覆盖整块（而不是「每个缓存窗口只读首段」）。
	block0 []int64
	block1 []int64
}

// newBenchEnv 构造夹具（b 可为 *testing.B 或 *testing.T——用 testing.TB）。
func newBenchEnv(tb testing.TB) *benchEnv {
	tb.Helper()
	probe := &benchProbeFS{LocalFS: syncpkg.NewLocalFS(tb.TempDir(), nil)}
	fs, err := NewFS(probe, Options{
		Secret:             []byte("test-secret-key-000"),
		Algorithm:          testAlgo,
		VolumeName:         "sd-bench",
		BlockletCacheBytes: -1, // 关闭明文 L1：只测窗口层
		Block: shardseal.BlockPolicy{
			Mode: "random", Min: 4 << 20, Max: 4 << 20,
			BlockletMode: "fixed", BlockletMin: 256 << 10, BlockletMax: 256 << 10,
		},
		TempDir: tb.TempDir(),
	})
	if err != nil {
		tb.Fatalf("NewFS: %v", err)
	}
	content := data(16 << 20)
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "load.bin",
		bytes.NewReader(content), int64(len(content)), 0); werr != nil {
		tb.Fatalf("WriteFile: %v", werr)
	}
	dir := tb.TempDir()
	store, serr := cache.OpenStore(filepath.Join(dir, "state.json"))
	if serr != nil {
		tb.Fatalf("OpenStore: %v", serr)
	}
	pool, perr := cache.Open(cache.Config{
		Storages: []cache.Storage{{Index: 0, Root: filepath.Join(dir, "disk")}},
		Store:    store,
		Volumes:  []string{"sd-bench"},
	})
	if perr != nil {
		tb.Fatalf("cache.Open: %v", perr)
	}
	if rerr := pool.Rebuild(); rerr != nil {
		tb.Fatalf("Rebuild: %v", rerr)
	}
	tb.Cleanup(func() { _ = pool.Close() })
	fs.opts.CachePool = pool
	ds := newStageDL(pool, "sd-bench", fs)
	// 关闭动态前瞻：后台预取会让「每 pass 计数」不可复现（预取属于另一维度，见 lookahead 用例）。
	ds.ahead = nil
	fs.stageDL = ds

	env := &benchEnv{fs: fs, probe: probe}
	e := fs.index["load.bin"]
	env.block0 = blockletOffsets(e.meta.Chunks[0])
	env.block1 = blockletOffsets(e.meta.Chunks[1])
	// 首次触达第 0 块（建立块索引/密钥派生等一次性开销），等后台静默后清零计数。
	readBenchWindow(tb, fs, env.block0[0])
	waitStageIdle(tb, fs)
	env.reset()
	return env
}

// blockletOffsets 返回某块**每个已用 blocklet** 的明文起点（升序；即客户端 256KiB 读粒度）。
func blockletOffsets(ci shardseal.ChunkInfo) []int64 {
	out := make([]int64, 0, len(ci.Blocklets))
	for _, bl := range ci.Blocklets {
		if bl.Used && bl.Size > 0 {
			out = append(out, bl.Offset)
		}
	}
	return out
}

// reset 清零底层计数。
func (e *benchEnv) reset() { e.probe.rangeCalls, e.probe.rangeBytes = 0, 0 }

// snapshot 返回当前累计计数。
func (e *benchEnv) snapshot() (int, int) { return e.probe.rangeCalls, e.probe.rangeBytes }

// readBenchWindow 读一个 256KiB 窗口（内容不校验，基准只关心远端成本）。
func readBenchWindow(tb testing.TB, fs *SecretdataFS, off int64) {
	tb.Helper()
	rc, err := fs.OpenRangeRead(context.Background(), "load.bin", off, 256<<10)
	if err != nil {
		tb.Fatalf("OpenRangeRead(%d): %v", off, err)
	}
	if _, rerr := io.ReadAll(rc); rerr != nil {
		tb.Fatalf("ReadAll(%d): %v", off, rerr)
	}
	_ = rc.Close()
}

// sequentialPass 顺序读第 0 块全部 16 个 256KiB blocklet 一遍，返回该 pass 的 (calls, bytes)。
func (e *benchEnv) sequentialPass(tb testing.TB) (int, int) {
	tb.Helper()
	e.reset()
	for _, off := range e.block0 {
		readBenchWindow(tb, e.fs, off)
	}
	return e.snapshot()
}

// invalidateAll 清空窗口条目（模拟重启/淘汰，使下一轮重新从远端取）。
func (e *benchEnv) invalidateAll() {
	if e.fs.stageDL != nil {
		e.fs.stageDL.invalidateAll()
	}
}

// BenchmarkCachedSource_Passes 场景 A/B 的**远端成本**基准（每个 pass 单独报次数/字节）。
//
// 运行：`go test -run '^$' -bench 'BenchmarkCachedSource_Passes' -benchtime=1x ./pkg/volume/secretdata/`
// （各 pass 由子基准内的显式循环完成，`-benchtime=1x` 即跑一轮）。
func BenchmarkCachedSource_Passes(b *testing.B) {
	b.Run("scenarioA/sequential", func(b *testing.B) {
		env := newBenchEnv(b)
		names := []string{"pass1_cold", "pass2_warm", "pass3_warm"}
		for i := 0; i < b.N; i++ {
			env.invalidateAll()
			for _, name := range names {
				calls, bytes := env.sequentialPass(b)
				b.ReportMetric(float64(calls), name+".range_calls")
				b.ReportMetric(float64(bytes), name+".range_bytes")
			}
		}
	})
	b.Run("scenarioB/cold-random-seek-other-block", func(b *testing.B) {
		env := newBenchEnv(b)
		// 「顺序后随机 seek 到另一个块的窗口」：第 1 块在顺序读第 0 块时完全未触达，
		// 每轮先清空缓存再按固定逆序访问第 1 块的每个窗口一次（冷 seek，每窗一次）。
		order := make([]int, 0, len(env.block1))
		for i := range slices.Backward(env.block1) {
			order = append(order, i)
		}
		for i := 0; i < b.N; i++ {
			env.invalidateAll()
			env.sequentialPass(b) // 顺序读第 0 块（不计入本场景数字）
			env.reset()
			for _, idx := range order {
				readBenchWindow(b, env.fs, env.block1[idx])
			}
			calls, bytes := env.snapshot()
			b.ReportMetric(float64(calls), "random_seek.range_calls")
			b.ReportMetric(float64(bytes), "random_seek.range_bytes")
		}
	})
}

// BenchmarkCachedSource_RepeatWindow 重复读同一窗口（热读稳态）。
//
// 每次 OpenRangeRead 读同一 256KiB 窗口：窗口条目与进程内 L1 均命中 ⇒ **每 op 的底层 Range
// 次数为 0、字节为 0**（`range_calls_per_op` / `range_bytes_per_op` 报告的是累计值除以 b.N）。
// 这里关闭前瞻（见 newBenchEnv），否则其它窗口的后台预取会让累计计数大于 0。
func BenchmarkCachedSource_RepeatWindow(b *testing.B) {
	env := newBenchEnv(b)
	off := env.block0[0]
	env.reset()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		readBenchWindow(b, env.fs, off)
	}
	calls, bytes := env.snapshot()
	b.ReportMetric(float64(calls)/float64(max(b.N, 1)), "range_calls_per_op")
	b.ReportMetric(float64(bytes)/float64(max(b.N, 1)), "range_bytes_per_op")
	b.ReportMetric(float64(calls), "range_calls_total")
	b.ReportMetric(float64(bytes), "range_bytes_total")
}

// waitStageIdle 等后台窗口预取完成（基准预热用）。
func waitStageIdle(tb testing.TB, fs *SecretdataFS) {
	tb.Helper()
	testutil.WaitFor(tb, 20*time.Second, func() bool {
		if fs.stageDL == nil {
			return true
		}
		fs.stageDL.mu.Lock()
		defer fs.stageDL.mu.Unlock()
		return len(fs.stageDL.inflight) == 0
	}, "后台窗口预取应在时限内静默")
}
