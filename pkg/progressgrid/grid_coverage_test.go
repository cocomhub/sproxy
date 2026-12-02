// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package progressgrid_test

import (
	"math/rand"
	"testing"

	"github.com/cocomhub/sproxy/pkg/progressgrid"
)

// TestBuilder_OverlappingRangesCountOnce 锁定「重复覆盖不得把覆盖率算高」：
// `Filled`/`Covered`/`CoverageBP` 必须是**并集**口径，不是「各区间长度之和」。
//
// 真实触发路径（2026-12-02 生产核查）：同一原始文件既有**整文件条目**（写穿留下）又有
// 多个**窗口条目**（后续区间读回填）⇒ 网格收到互相重叠的 piece；旧实现逐区间累加
// `Filled`（只在单格内做上限钳制），于是 covered 虚高、coverage_bp 甚至超过 100%，
// 而 `grid.spans`（并集）却是对的 ⇒ 同一响应里两个字段自相矛盾。
func TestBuilder_OverlappingRangesCountOnce(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	b := progressgrid.New(8*mib, 4*mib)
	// 整文件条目 + 两个窗口条目（完全被整文件覆盖）。
	b.SetRange(0, 8*mib, "", nil)
	b.SetRange(0, 4*mib, "", nil)
	b.SetRange(4*mib, 4*mib, "", nil)
	g := b.Finish()
	if g.Covered != 8*mib {
		t.Fatalf("covered = %d，期望 8 MiB（并集口径）", g.Covered)
	}
	if g.CoverageBP != 10000 {
		t.Fatalf("coverage_bp = %d，期望 10000（不得超过 100%%）", g.CoverageBP)
	}
	for i, c := range g.Cells {
		if c.Filled != c.Length {
			t.Fatalf("cell[%d].filled = %d / %d，期望满格且不翻倍", i, c.Filled, c.Length)
		}
	}
	// spans 与 covered 必须同一口径。
	var spanSum int64
	for _, sp := range g.Spans {
		spanSum += sp.End - sp.Start
	}
	if spanSum != g.Covered {
		t.Fatalf("spans 长度和 = %d 与 covered = %d 不一致", spanSum, g.Covered)
	}
}

// TestBuilder_SpansAndFilledAlwaysAgree 是**随机序列**不变量测试：无论区间怎么重叠/裁剪，
// `Σ|spans|`、`Σ cells.Filled`、`Covered` 三者必须恒等，且 `CoverageBP <= 10000`。
//
// 固定种子 ⇒ 失败可原样复现。此前的独立实现里三者会漂移（实测 194/200 个序列不一致，
// covered 比并集多出最多 ~2.4 MiB）。
func TestBuilder_SpansAndFilledAlwaysAgree(t *testing.T) {
	t.Parallel()
	const total = 40 << 20
	rng := rand.New(rand.NewSource(7))
	for trial := range 200 {
		b := progressgrid.New(total, 4<<20)
		for range 30 {
			// 含越界起点/超长区间，覆盖 clampRange 分支。
			b.SetRange(rng.Int63n(total)-rng.Int63n(total/4), rng.Int63n(8<<20)+1, "", nil)
		}
		g := b.Finish()
		var spanSum, filledSum int64
		for _, sp := range g.Spans {
			if sp.End <= sp.Start {
				t.Fatalf("trial %d: 非法区间 %+v", trial, sp)
			}
			spanSum += sp.End - sp.Start
		}
		for _, c := range g.Cells {
			if c.Filled < 0 || c.Filled > c.Length {
				t.Fatalf("trial %d: cell %+v 的 filled 越界", trial, c)
			}
			filledSum += c.Filled
		}
		if spanSum != filledSum || spanSum != g.Covered {
			t.Fatalf("trial %d: spans=%d filled=%d covered=%d（三者必须并集同口径）",
				trial, spanSum, filledSum, g.Covered)
		}
		if g.CoverageBP > 10000 {
			t.Fatalf("trial %d: coverage_bp=%d 超过 100%%", trial, g.CoverageBP)
		}
		// spans 必须升序且互不相邻/重叠（相邻会被合并）。
		for i := 1; i < len(g.Spans); i++ {
			if g.Spans[i].Start <= g.Spans[i-1].End {
				t.Fatalf("trial %d: spans 未合并且未升序 %+v", trial, g.Spans)
			}
		}
	}
}
