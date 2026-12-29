// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package progressgrid_test

import (
	"math"
	"testing"

	"github.com/cocomhub/sproxy/pkg/progressgrid"
)

const mib = int64(1 << 20)

// TestBuilder_CoverageStates 锁定三种覆盖率推断：0 ⇒ pending、部分 ⇒ partial、满 ⇒ done。
func TestBuilder_CoverageStates(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(4*mib, mib)
	b.SetRange(0, mib, "", nil)     // 整格
	b.SetRange(mib, mib/4, "", nil) // 1/4 格
	if got := b.Finish(); len(got.Cells) != 4 {
		t.Fatalf("cells = %d, want 4", len(got.Cells))
	}
	g := b.Finish()
	want := []progressgrid.State{
		progressgrid.StateDone, progressgrid.StatePartial,
		progressgrid.StatePending, progressgrid.StatePending,
	}
	for i, st := range want {
		if g.Cells[i].State != st {
			t.Fatalf("cell[%d].state = %q, want %q", i, g.Cells[i].State, st)
		}
	}
	if g.Cells[1].Filled != mib/4 {
		t.Fatalf("cell[1].filled = %d, want %d", g.Cells[1].Filled, mib/4)
	}
	if g.Covered != mib+mib/4 || g.CoverageBP != 3125 {
		t.Fatalf("covered=%d bp=%d, want %d/3125", g.Covered, g.CoverageBP, mib+mib/4)
	}
}

// TestBuilder_ExplicitStateOverridesCoverage 锁定显式状态优先（active/failed/unknown）。
func TestBuilder_ExplicitStateOverridesCoverage(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(3*mib, mib)
	b.SetRange(mib, mib, progressgrid.StateActive, nil) // 满格但进行中
	b.SetCellState(2, progressgrid.StateFailed, "boom")
	g := b.Finish()
	if g.Cells[1].State != progressgrid.StateActive {
		t.Fatalf("cell[1] = %q, want active（显式状态不得被覆盖率覆盖）", g.Cells[1].State)
	}
	if g.Cells[2].State != progressgrid.StateFailed || g.Cells[2].Note != "boom" {
		t.Fatalf("cell[2] = %+v, want failed/boom", g.Cells[2])
	}
}

// TestBuilder_RefsSplitAndSorted 锁定物理落点按格切分、偏移换算与稳定排序。
func TestBuilder_RefsSplitAndSorted(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(2*mib, mib)
	// 一个 1.5 MiB 的窗口从 0.5 MiB 开始 ⇒ 跨两格，各自切片。
	b.SetRange(mib/2, mib+mib/2, "", &progressgrid.Ref{
		Volume: "mydisk", Path: "s/aa/bb/blob1", Offset: 100, Kind: "window", State: "clean",
	})
	g := b.Finish()
	if len(g.Cells[0].Refs) != 1 || g.Cells[0].Refs[0].Length != mib/2 || g.Cells[0].Refs[0].Offset != 100 {
		t.Fatalf("cell[0].refs = %+v", g.Cells[0].Refs)
	}
	if len(g.Cells[1].Refs) != 1 || g.Cells[1].Refs[0].Length != mib || g.Cells[1].Refs[0].Offset != 100+mib/2 {
		t.Fatalf("cell[1].refs = %+v", g.Cells[1].Refs)
	}
	// 同格多落点：按 volume→path→offset 排序（与输入顺序无关）。
	b2 := progressgrid.New(mib, mib)
	b2.SetRange(0, mib, "", &progressgrid.Ref{Volume: "z", Path: "p2", Offset: 0})
	b2.SetRange(0, mib, "", &progressgrid.Ref{Volume: "a", Path: "p9", Offset: 5})
	b2.SetRange(0, mib, "", &progressgrid.Ref{Volume: "a", Path: "p9", Offset: 1})
	refs := b2.Finish().Cells[0].Refs
	if len(refs) != 3 || refs[0].Volume != "a" || refs[0].Offset != 1 || refs[1].Offset != 5 || refs[2].Volume != "z" {
		t.Fatalf("refs order = %+v", refs)
	}
}

// TestBuilder_AddRefDoesNotFill 锁定 AddRef 只补落点、不改变覆盖（避免把「有引用」误判为已缓存）。
func TestBuilder_AddRefDoesNotFill(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(mib, mib)
	b.AddRef(0, mib, progressgrid.Ref{Volume: "v", Path: "p"})
	g := b.Finish()
	if g.Cells[0].Filled != 0 || g.Cells[0].State != progressgrid.StatePending {
		t.Fatalf("cell = %+v, want pending/filled=0", g.Cells[0])
	}
	if len(g.Cells[0].Refs) != 1 {
		t.Fatalf("refs = %+v", g.Cells[0].Refs)
	}
}

// TestBuilder_ClampsOutOfRange 锁定越界区间被裁剪（不 panic、不虚增覆盖）。
func TestBuilder_ClampsOutOfRange(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(mib, mib)
	// 负数起点：起点夹到 0，长度相应缩短（[-1MiB, +0.5MiB) ⇒ [0, 0.5MiB)）。
	b.SetRange(-mib, mib+mib/2, "", nil)
	if g := b.Finish(); g.Cells[0].Filled != mib/2 {
		t.Fatalf("负数起点裁剪 = %+v, want filled=0.5MiB", g.Cells[0])
	}
	// 超出末尾：终点夹到 total，最终全覆盖且覆盖率不超 100%。
	b.SetRange(mib/2, 2*mib, "", nil)
	g := b.Finish()
	if g.Cells[0].Filled != mib || g.Covered != mib || g.CoverageBP != 10000 {
		t.Fatalf("grid = %+v, want 全覆盖且不超 100%%", g)
	}
	// 完全越界 ⇒ 无变化。
	b2 := progressgrid.New(mib, mib)
	b2.SetRange(2*mib, mib, "", nil)
	if b2.Finish().Covered != 0 {
		t.Fatal("越界区间不应产生覆盖")
	}
}

// TestBuilder_AutoEnlargesBasis 锁定单元上限：超限时 2× 放大 basis 并置 Truncated。
func TestBuilder_AutoEnlargesBasis(t *testing.T) {
	t.Parallel()
	total := int64(100 << 30) // 100 GiB
	b := progressgrid.New(total, 256<<10)
	if !b.Truncated() {
		t.Fatal("256 KiB 粒度下应触发放大")
	}
	if b.Basis() <= 256<<10 {
		t.Fatalf("basis = %d, want > 256 KiB", b.Basis())
	}
	g := b.Finish()
	if len(g.Cells) > 8192 {
		t.Fatalf("cells = %d, 超过上限", len(g.Cells))
	}
	// 最后一格必须收口到 total（不越界）。
	last := g.Cells[len(g.Cells)-1]
	if last.Offset+last.Length != total {
		t.Fatalf("last cell end = %d, want %d", last.Offset+last.Length, total)
	}
	// 4 MiB 的普通文件不应放大。
	if b2 := progressgrid.New(4*mib, mib); b2.Truncated() {
		t.Fatal("小文件不应触发放大")
	}
}

// TestBuilder_ZeroAndEmpty 锁定 0 字节文件与非法参数。
func TestBuilder_ZeroAndEmpty(t *testing.T) {
	t.Parallel()
	g := progressgrid.New(0, 4*mib).Finish()
	if g.Total != 0 || len(g.Cells) != 0 || g.CoverageBP != 0 {
		t.Fatalf("empty grid = %+v", g)
	}
	// basis<=0 ⇒ 归一为 1；负数 total ⇒ 0。
	g = progressgrid.New(-5, 0).Finish()
	if g.Total != 0 || g.Basis != 1 {
		t.Fatalf("normalized = %+v", g)
	}
}

// TestValidState 锁定状态词汇（消费者映射错误时尽早暴露）。
func TestValidState(t *testing.T) {
	t.Parallel()
	for _, s := range []progressgrid.State{
		progressgrid.StatePending, progressgrid.StateActive, progressgrid.StateDone,
		progressgrid.StatePartial, progressgrid.StateFailed, progressgrid.StateSkipped,
		progressgrid.StateUnknown,
	} {
		if !progressgrid.ValidState(s) {
			t.Fatalf("%q 应为合法状态", s)
		}
	}
	if progressgrid.ValidState("weird") {
		t.Fatal("未知状态不应合法")
	}
}

// TestBuilder_CellIndex 锁定偏移→单元定位（越界 -1）。
func TestBuilder_CellIndex(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(4*mib, mib)
	if got := b.CellIndex(0); got != 0 {
		t.Fatalf("CellIndex(0) = %d", got)
	}
	if got := b.CellIndex(3*mib + 1); got != 3 {
		t.Fatalf("CellIndex(3MiB+1) = %d", got)
	}
	if got := b.CellIndex(4 * mib); got != -1 {
		t.Fatalf("CellIndex(total) = %d, want -1", got)
	}
	if got := b.CellIndex(-1); got != -1 {
		t.Fatalf("CellIndex(-1) = %d, want -1", got)
	}
}

// TestBuilder_SpansAreAuthoritativeLogicalCoverage 锁定 `Builder` 输出的**权威逻辑覆盖区间**：
// `Filled` 只有字节数，**丢失位置**（格中间命中与前缀命中无法区分）；`Spans` 精确给出
// 「哪些逻辑字节真的已缓存」，供 CLII/Web 直接展示，不再靠 filled 前缀近似。
//
// 背景（2026-12-02 生产实测）：`Ref.Offset` 是**物理内偏移**（`shiftRef` 只加格内 delta），
// 与逻辑坐标不是同一坐标系 ⇒ 客户端把 refs 当逻辑区间会得到完全错误的偏移。
func TestBuilder_SpansAreAuthoritativeLogicalCoverage(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(4*mib, mib)
	// 只在**格中间**命中 0.5 MiB（模拟 blocklet 随机落盘）。
	b.SetRange(mib+mib/2, mib/2, "", &progressgrid.Ref{Volume: "v", Path: "blob", Offset: 999999, Kind: "window"})
	g := b.Finish()
	want := []progressgrid.Span{{Start: mib + mib/2, End: 2 * mib}}
	if len(g.Spans) != 1 || g.Spans[0] != want[0] {
		t.Fatalf("spans = %+v，期望 %+v（必须精确到实际覆盖的逻辑字节，不能是格前缀）", g.Spans, want)
	}
	if g.Cells[1].Filled != mib/2 {
		t.Fatalf("filled 应只反映字节数：%+v", g.Cells[1])
	}
	// 相邻/重叠区间合并；跨越格边界不切断。
	b2 := progressgrid.New(4*mib, mib)
	b2.SetRange(0, mib/2, "", nil)
	b2.SetRange(mib/2, mib, "", nil) // 与上一段相接 ⇒ 合并
	g2 := b2.Finish()
	if len(g2.Spans) != 1 || g2.Spans[0].Start != 0 || g2.Spans[0].End != mib+mib/2 {
		t.Fatalf("相邻区间应合并且不按格切断：%+v", g2.Spans)
	}
}

// TestNew_HugeBasisDoesNotOverflowCellCount 锁定 ceil(total/basis) 不得用 total+basis-1 计算：
// basis 接近 MaxInt64 时相加溢出为负 ⇒ n=0（100 字节文件返回 0 格、覆盖区间也无格可落）。
// 缓存单文件网格的 basis 来自请求 query（用户可控）。
func TestNew_HugeBasisDoesNotOverflowCellCount(t *testing.T) {
	t.Parallel()
	b := progressgrid.New(100, math.MaxInt64)
	b.SetRange(0, 100, "", nil)
	g := b.Finish()
	if len(g.Cells) != 1 {
		t.Fatalf("巨大 basis 应仍产出 1 个单元, got cells=%d", len(g.Cells))
	}
	if g.Cells[0].Length != 100 || g.Covered != 100 || g.Cells[0].State != progressgrid.StateDone {
		t.Fatalf("单元/覆盖不符: cell=%+v covered=%d state=%s", g.Cells[0], g.Covered, g.Cells[0].State)
	}
}
