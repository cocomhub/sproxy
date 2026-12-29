// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package progressgrid 提供**与消费者无关**的分块进度网格投影。
//
// 用途（同一实现，多消费者）：
//   - 远程卷本地缓存：按原始文件聚合后的「哪些区间已缓存」；
//   - 云端下载/分块上传等长任务：块级进度可视化。
//
// 设计要点（docs/designs/2026-12-01-cache-original-file-progress-grid.md）：
//   - 状态词汇全仓统一（pending/active/done/partial/failed/skipped/unknown）；
//   - 单元状态由**覆盖率**推断（0 ⇒ pending、部分 ⇒ partial、满 ⇒ done），显式状态可覆盖
//     （下载中/失败优先于覆盖率推断）；
//   - 单元数有硬上限（maxCells），超限自动**放大** basis（2× 递增）并置 Truncated，
//     保证 100 GiB 级文件也能稳定渲染；
//   - 只承载区间/状态/物理落点，**不承载内容**（进度可视化不得变成内容浏览器）。
package progressgrid

import (
	"sort"
)

// State 是块状态（全仓统一词汇；消费者只做映射，不新造同义词）。
type State string

const (
	// StatePending 等待（尚未开始/未缓存）。
	StatePending State = "pending"
	// StateActive 进行中（下载/写入/校验中）。
	StateActive State = "active"
	// StateDone 已完成（区间被完整覆盖）。
	StateDone State = "done"
	// StatePartial 已完成但未填满（有字节但未覆盖整格）。
	StatePartial State = "partial"
	// StateFailed 失败。
	StateFailed State = "failed"
	// StateSkipped 跳过（策略决定不做）。
	StateSkipped State = "skipped"
	// StateUnknown 未知（元数据缺失/不可判定）。
	StateUnknown State = "unknown"
)

// ValidState 报告 s 是否属于统一词汇（消费者映射错误时尽早暴露）。
func ValidState(s State) bool {
	switch s {
	case StatePending, StateActive, StateDone, StatePartial, StateFailed, StateSkipped, StateUnknown:
		return true
	}
	return false
}

// Ref 是物理落点（缓存条目/分块/请求），**不携带内容**。
type Ref struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"` // 物理内偏移
	Length int64  `json:"length,omitempty"`
	State  State  `json:"state,omitempty"` // 该物理片段自身状态（如 awaiting_upload）
	Kind   string `json:"kind,omitempty"`  // window|whole|chunk|blocklet
}

// Cell 是一个网格单元（逻辑区间）。
type Cell struct {
	Index  int    `json:"index"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	Filled int64  `json:"filled"`
	State  State  `json:"state"`
	Refs   []Ref  `json:"refs,omitempty"`
	Note   string `json:"note,omitempty"`
}

// Span 是**已缓存的逻辑字节区间**（[Start, End)，升序、互不相邻/重叠）。
//
// 为什么必须由服务端给出：`Cell.Filled` 只有字节数、**丢失位置**——格中间命中与前缀
// 命中无法区分（blocklet 随机落盘时两者都常见）；而 `Ref.Offset` 是**物理内偏移**，
// 与逻辑坐标不是同一坐标系。客户端拿这两个拼「已缓存区间」必然错（生产实测：已缓存
// 604–804 MiB 与未缓存 616–624 MiB 重叠）。
type Span struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// Grid 是整份文件的网格投影。
type Grid struct {
	Total      int64  `json:"total"`
	Basis      int64  `json:"basis"`
	Cells      []Cell `json:"cells"`
	Spans      []Span `json:"spans,omitempty"` // 已缓存的逻辑字节区间（权威口径）
	Covered    int64  `json:"covered"`
	CoverageBP int    `json:"coverage_bp"` // 万分比（避免浮点漂移）
	Truncated  bool   `json:"truncated"`   // 单元数曾超上限 ⇒ basis 被自动放大
}

// maxCells 是单元数硬上限（100 GiB / 16 MiB = 6400 格；再大继续放大）。
const maxCells = 8192

// Builder 累积区间覆盖与物理落点，Finish 时产出 Grid。
//
// 非并发安全：调用方按请求构建（一次构建一次消费）。
type Builder struct {
	// spans 记录每个**已覆盖区间**的逻辑坐标（SetRange 的输入），Finish 时合并去碎片。
	// 与 cells 并行维护：cells 供网格渲染，spans 供「已缓存区间」摘要（位置精确）。
	spans []Span

	total int64
	basis int64
	cells []Cell
	trunc bool
}

// New 构造构建器：total 为逻辑总长（<0 按 0），basis 为单元粒度（<=0 按 1）。
func New(total, basis int64) *Builder {
	if total < 0 {
		total = 0
	}
	if basis <= 0 {
		basis = 1
	}
	b := &Builder{total: total, basis: basis}
	b.fit()
	return b
}

// fit 在单元数超上限时放大 basis（2× 递增），直到满足 maxCells 或 basis > total。
func (b *Builder) fit() {
	for b.basis > 0 && b.total > 0 && ceilCellCount(b.total, b.basis) > maxCells {
		b.basis *= 2
		b.trunc = true
	}
	n := 0
	if b.total > 0 {
		n = int(ceilCellCount(b.total, b.basis))
	}
	if cap(b.cells) < n {
		b.cells = make([]Cell, n)
	} else {
		b.cells = b.cells[:n]
	}
	for i := range b.cells {
		off := int64(i) * b.basis
		length := b.basis
		if remain := b.total - off; remain < length {
			length = remain
		}
		b.cells[i] = Cell{Index: i, Offset: off, Length: length}
	}
}

// ceilCellCount 计算 ceil(total/basis)（total>0, basis>0）。用 (total-1)/basis+1
// 避免 total+basis-1 在 basis 接近 MaxInt64 时溢出成负数（会把单元数算成 0）。
func ceilCellCount(total, basis int64) int64 {
	return (total-1)/basis + 1
}

// SetRange 标记 [offset, offset+length) 的覆盖字节与状态（显式状态优先于覆盖率推断）。
//
// 典型用法：
//   - 缓存命中整窗：SetRange(off, len, StateDone, nil)
//   - 窗口片段部分覆盖：SetRange(off, len, "", nil)（state 为空 ⇒ 交给覆盖率推断）
//   - 下载中：SetRange(off, len, StateActive, nil)
//
// refs 为 nil 时不登记物理落点；非 nil 时追加到被覆盖的每个单元。
func (b *Builder) SetRange(offset, length int64, st State, ref *Ref) {
	if b == nil || length <= 0 {
		return
	}
	offset, end := b.clampRange(offset, length)
	if end <= offset {
		return
	}
	b.spans = append(b.spans, Span{Start: offset, End: end})
	for i := int(offset / b.basis); i < len(b.cells); i++ {
		c := &b.cells[i]
		if c.Offset >= end {
			break
		}
		start, stop := overlapCell(c, offset, end)
		if stop <= start {
			continue
		}
		// **不在此累加 Filled**：多个区间可能重叠（整文件条目 + 窗口条目，或同一窗口被
		// 反复回填），逐区间相加会把覆盖率算高（生产实测 covered 比并集多 196 B，
		// 极端情况可超 100%）。Filled 在 Finish 由合并后的 `spans` 并集统一计算。
		if st != "" && st != StatePartial {
			// 显式状态（done/active/failed/…）覆盖覆盖率推断。
			c.State = st
		}
		if ref != nil {
			c.Refs = append(c.Refs, shiftRef(*ref, start-offset, stop-start))
		}
	}
}

// clampRange 把 [offset, offset+length) 夹到 [0,total)（负数起点按 0 起、长度相应缩短）。
func (b *Builder) clampRange(offset, length int64) (int64, int64) {
	if offset < 0 {
		length += offset
		offset = 0
	}
	end := min(offset+length, b.total)
	return offset, end
}

// overlapCell 返回区间 [start,end) 与单元 c 的交集。
func overlapCell(c *Cell, start, end int64) (int64, int64) {
	s := max(c.Offset, start)
	e := end
	if cellEnd := c.Offset + c.Length; e > cellEnd {
		e = cellEnd
	}
	return s, e
}

// shiftRef 按「本单元内的相对起点/长度」复制落点（不改原 ref）。
func shiftRef(ref Ref, delta, length int64) Ref {
	r := ref
	r.Offset += delta
	r.Length = length
	return r
}

// AddRef 只登记物理落点（不改变 filled/状态），用于同一逻辑区间被多个物理片段覆盖。
func (b *Builder) AddRef(offset, length int64, ref Ref) {
	if b == nil || length <= 0 {
		return
	}
	end := offset + length
	for i := int(offset / b.basis); i < len(b.cells); i++ {
		c := &b.cells[i]
		if c.Offset >= end {
			break
		}
		start := max(offset, c.Offset)
		stop := min(end, c.Offset+c.Length)
		if stop <= start {
			continue
		}
		r := ref
		r.Offset += start - offset
		r.Length = stop - start
		c.Refs = append(c.Refs, r)
	}
}

// SetCellState 显式设置某单元状态（越界忽略）；用于 failed/unknown 等非覆盖语义。
func (b *Builder) SetCellState(index int, st State, note string) {
	if b == nil || index < 0 || index >= len(b.cells) {
		return
	}
	b.cells[index].State = st
	if note != "" {
		b.cells[index].Note = note
	}
}

// Finish 结算状态与覆盖率并返回不可变投影。
//
// 规则：显式状态（active/failed/skipped/unknown）保留；否则按 filled 推断
// （0 ⇒ pending、部分 ⇒ partial、满 ⇒ done）。
func (b *Builder) Finish() Grid {
	if b == nil {
		return Grid{}
	}
	// 先合并区间（并集），再据此回填每格 Filled —— 保证 `Spans`/`Cells[].Filled`/`Covered`
	// 三者**同一口径**（都是并集），不会因重叠区间虚高。
	merged := mergeSpans(b.spans)
	b.fillFromSpans(merged)
	var covered int64
	for i := range b.cells {
		c := &b.cells[i]
		if c.State == "" {
			switch {
			case c.Filled <= 0:
				c.State = StatePending
			case c.Filled >= c.Length:
				c.State = StateDone
			default:
				c.State = StatePartial
			}
		}
		covered += c.Filled
		// 落点稳定排序：物理卷 → 路径 → 偏移（避免 map 迭代顺序导致的抖动）。
		sort.SliceStable(c.Refs, func(x, y int) bool {
			if c.Refs[x].Volume != c.Refs[y].Volume {
				return c.Refs[x].Volume < c.Refs[y].Volume
			}
			if c.Refs[x].Path != c.Refs[y].Path {
				return c.Refs[x].Path < c.Refs[y].Path
			}
			return c.Refs[x].Offset < c.Refs[y].Offset
		})
	}
	g := Grid{Total: b.total, Basis: b.basis, Cells: b.cells, Covered: covered,
		Truncated: b.trunc, Spans: merged}
	if b.total > 0 {
		g.CoverageBP = min(int(covered*10000/b.total), 10000)
	}
	return g
}

// mergeSpans 合并相邻/重叠区间并升序排序（返回新切片，不改输入）。
//
// 单位是**逻辑字节**，与 cells 的格边界无关：跨格的连续覆盖必须是一段（否则「已缓存
// 区间」会被格边界切碎，与「未缓存区间」的段数对不上）。
func mergeSpans(spans []Span) []Span {
	if len(spans) == 0 {
		return nil
	}
	cp := make([]Span, len(spans))
	copy(cp, spans)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].Start != cp[j].Start {
			return cp[i].Start < cp[j].Start
		}
		return cp[i].End < cp[j].End
	})
	out := cp[:1]
	for _, sp := range cp[1:] {
		last := &out[len(out)-1]
		if sp.Start <= last.End { // 相邻（<=）或重叠 ⇒ 合并
			if sp.End > last.End {
				last.End = sp.End
			}
			continue
		}
		out = append(out, sp)
	}
	return out
}

// fillFromSpans 用**并集区间**重算每格 Filled（调用方须已合并、升序且互不重叠）。
//
// 位置与 `SetRange` 的逐区间累加关键区别：重叠区间只算一次，因此
// `Σ cells.Filled == Σ|spans| == Covered` 恒成立（否则覆盖率会虚高，极端可超 100%）。
func (b *Builder) fillFromSpans(merged []Span) {
	for i := range b.cells {
		b.cells[i].Filled = 0
	}
	for _, sp := range merged {
		for i := int(sp.Start / b.basis); i < len(b.cells); i++ {
			c := &b.cells[i]
			if c.Offset >= sp.End {
				break
			}
			start, stop := overlapCell(c, sp.Start, sp.End)
			if stop > start {
				c.Filled += stop - start
			}
		}
	}
}

// Basis 返回当前生效的单元粒度（可能因超限被放大）。
func (b *Builder) Basis() int64 {
	if b == nil {
		return 0
	}
	return b.basis
}

// Truncated 报告 basis 是否被放大过。
func (b *Builder) Truncated() bool {
	if b == nil {
		return false
	}
	return b.trunc
}

// CellIndex 返回逻辑偏移所在单元下标（越界返回 -1）。
func (b *Builder) CellIndex(offset int64) int {
	if b == nil || offset < 0 || offset >= b.total {
		return -1
	}
	return int(offset / b.basis)
}
