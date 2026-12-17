// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// progress-grid.test.js —— 通用分块进度网格纯函数单测（node --test）。

import test from 'node:test';
import assert from 'node:assert/strict';

import {
  pgBytes,
  pgLegend,
  pgStateClass,
  pgStateLabel,
  pgLayout,
  pgCellTitle,
  pgCoverage,
  pgShortPath,
  pgFromChunks,
  pgChunkState,
  pgMergeSpans,
  pgCachedSpans,
  pgMissingRanges,
  pgSpanText,
  pgWindowRangeText,
  pgClipText,
} from './progress-grid.js';

const mib = 1024 * 1024;

function cell(over) {
  return Object.assign({ index: 0, offset: 0, length: 4 * mib, filled: 4 * mib, state: 'done', refs: [] }, over || {});
}

test('pgLegend：状态词汇固定顺序与中文标签（单一来源）', () => {
  const legend = pgLegend();
  assert.deepEqual(legend.map((x) => x.state), ['done', 'partial', 'active', 'pending', 'failed', 'skipped', 'unknown']);
  assert.equal(legend[0].label, '已完成');
  assert.equal(legend[1].label, '已完成但未填满');
});

test('pgStateClass/pgStateLabel：未知状态回落 pending，不静默丢弃', () => {
  assert.equal(pgStateClass('done'), 'pg-done');
  assert.equal(pgStateClass('weird'), 'pg-pending');
  assert.equal(pgStateLabel('partial'), '已完成但未填满');
  assert.equal(pgStateLabel('weird'), 'weird');
});

test('pgLayout：32 列布局、坐标、填充比例与提示文案', () => {
  const cells = [];
  for (let i = 0; i < 70; i++) {
    cells.push(cell({ index: i, offset: i * 4 * mib }));
  }
  const layout = pgLayout({ cells }, 32);
  assert.equal(layout.cols, 32);
  assert.equal(layout.rows, 3);
  assert.deepEqual({ x: layout.cells[0].x, y: layout.cells[0].y }, { x: 0, y: 0 });
  assert.deepEqual({ x: layout.cells[33].x, y: layout.cells[33].y }, { x: 1, y: 1 });
  // 非法 cols ⇒ 默认 32。
  assert.equal(pgLayout({ cells }, 0).cols, 32);
  // 空网格。
  assert.deepEqual(pgLayout({}, 16), { cols: 16, rows: 0, cells: [] });
});

test('pgLayout：部分填充比例按 filled/length 计算并夹到 [0,100]', () => {
  const layout = pgLayout({ cells: [cell({ filled: 1 * mib, length: 4 * mib })] }, 8);
  assert.equal(layout.cells[0].pct, 25);
  const over = pgLayout({ cells: [cell({ filled: 9 * mib, length: 4 * mib })] }, 8);
  assert.equal(over.cells[0].pct, 100);
});

test('pgCellTitle：语义化位置（第 N 块 + 逻辑区间 + 百分比 + 物理落点）', () => {
  const title = pgCellTitle(cell({
    index: 2,
    offset: 8 * mib,
    filled: 2 * mib,
    state: 'partial',
    refs: [{ volume: 'mydisk', path: 's/ab/cd/blob', offset: 0, length: 2 * mib, kind: 'window', state: 'clean' }],
  }), 50);
  assert.match(title, /第 3 块/);
  assert.match(title, /逻辑 8\.0 MiB – 12\.0 MiB/);
  assert.match(title, /已完成但未填满/);
  assert.match(title, /50%/);
  assert.match(title, /mydisk:s\/ab\/cd\/blob@0 B–2\.0 MiB · window · clean/);
});

test('pgCellTitle：无落点时只给状态（不伪造物理位置）', () => {
  const title = pgCellTitle(cell({ state: 'pending', filled: 0 }), 0);
  assert.match(title, /等待（未缓存）/);
  assert.doesNotMatch(title, /物理落点/);
});

test('pgCellTitle：多落点超过 3 个时折叠', () => {
  const refs = [];
  for (let i = 0; i < 5; i++) {
    refs.push({ volume: 'v', path: 'p' + i, offset: 0, length: 1 });
  }
  const title = pgCellTitle(cell({ refs }), 100);
  assert.match(title, /物理落点（5）/);
  assert.match(title, /…共 5 个/);
});

test('pgBytes / pgCoverage：二进制档与万分比', () => {
  assert.equal(pgBytes(0), '0 B');
  assert.equal(pgBytes(1024), '1.0 KiB');
  assert.equal(pgBytes(4 * mib), '4.0 MiB');
  assert.equal(pgCoverage(10000), '100.0%');
  assert.equal(pgCoverage(3125), '31.3%');
  assert.equal(pgCoverage(0), '0.0%');
});

test('pgShortPath：长路径中间省略，短路径原样', () => {
  assert.equal(pgShortPath('abc'), 'abc');
  const s = 'jav/makers/example/EXAMPLE-001/EXAMPLE-001 サンプルタイトル.mp4';
  const out = pgShortPath(s, 10, 8);
  assert.ok(out.length < s.length);
  assert.ok(out.includes('…'));
  assert.ok(out.startsWith('jav/makers'));
  assert.ok(out.endsWith(s.slice(-8)));
});

test('pgChunkState：phase+填充+前沿 → 统一状态（唯一判据）', () => {
  assert.equal(pgChunkState('done', 4, 4, false), 'done');
  assert.equal(pgChunkState('downloading', 1, 4, true), 'partial');  // 有字节但未满
  assert.equal(pgChunkState('downloading', 0, 4, true), 'active');   // 前沿且尚未写入
  assert.equal(pgChunkState('downloading', 0, 4, false), 'pending'); // 同块后续格不得标 active
  assert.equal(pgChunkState('failed', 0, 4, true), 'failed');
  assert.equal(pgChunkState('failed', 2, 4, false), 'failed');       // 失败覆盖整块
  assert.equal(pgChunkState('cancelled', 2, 4, false), 'skipped');
  assert.equal(pgChunkState('', 0, 4, false), 'pending');
  assert.equal(pgChunkState('', 2, 4, false), 'partial');
});

test('pgFromChunks：分块数组 → 统一网格（1MiB 小格 + 状态 + 覆盖率）', () => {
  const grid = pgFromChunks([
    { index: 0, offset: 0, length: 4 << 20, phase: 'done', done: 4 << 20, source: 'share' },
    { index: 1, offset: 4 << 20, length: 4 << 20, phase: 'downloading', done: 1 << 20, source: 'acct' },
    { index: 2, offset: 8 << 20, length: 2 << 20, phase: 'failed', done: 0 },
  ]);
  assert.equal(grid.cells.length, 10); // 4 + 4 + 2 个 1MiB 小格
  assert.equal(grid.cells[0].state, 'done');
  assert.equal(grid.cells[4].state, 'done');    // 第 2 块第 1 小格已满（已下 1MiB）
  assert.equal(grid.cells[5].state, 'active');  // 前沿格：尚未写入
  assert.equal(grid.cells[6].state, 'pending'); // 同块后续格不得标 active
  assert.equal(grid.cells[8].state, 'failed');  // 失败块整体标红
  assert.equal(grid.total, 10 << 20);
  assert.equal(grid.covered, 5 << 20);
  assert.equal(grid.coverage_bp, 5000);
  // 来源与说明进 note（供悬停展示），不影响状态。
  assert.match(grid.cells[0].note, /chunk #0 · share/);
  assert.match(grid.cells[0].refs[0].kind, /chunk/);
});

test('pgFromChunks：空/非法输入不伪造数据', () => {
  assert.deepEqual(pgFromChunks([]).cells, []);
  assert.equal(pgFromChunks(null).total, 0);
  assert.equal(pgFromChunks(null).coverage_bp, 0);
  // 乱序输入按 index 排序（与后端 chunk 顺序一致）。
  const g = pgFromChunks([{ index: 2, offset: 8, length: 4 }, { index: 0, offset: 0, length: 4 }]);
  assert.deepEqual(g.cells.map((c) => c.offset), [0, 8]);
});

test('pgFromChunks：单元带结构化 chunk/source/phase（消费者不靠 note 正则）', () => {
  const g = pgFromChunks([{ index: 7, offset: 0, length: 2 << 20, phase: 'downloading', done: 1 << 20, source: 'acct' }],
    { sub: 2 });
  assert.equal(g.cells[0].chunk, 7);
  assert.equal(g.cells[0].source, 'acct');
  assert.equal(g.cells[0].phase, 'downloading');
});

test('pgMergeSpans：已缓存/缺失两视角共用同一合并（相邻+重叠）', () => {
  const cells = [
    { offset: 0, length: 10, filled: 10 },
    { offset: 10, length: 10, filled: 5 }, // 相邻且有填充 ⇒ cache 视角合并
    { offset: 20, length: 10, filled: 10 },
  ];
  assert.deepEqual(pgMergeSpans(cells, true), [{ start: 0, end: 30 }]);
  // 缺失视角：只有 [10,20) 未填满。
  assert.deepEqual(pgMergeSpans(cells, false), [{ start: 10, end: 20 }]);
});

test('pgMissingRanges：最小长度过滤 + 段数上限 + 长度文案', () => {
  const mib = 1024 * 1024;
  const cells = [
    { offset: 0, length: 4 * mib, filled: 4 * mib },
    { offset: 4 * mib, length: 4 * mib, filled: 0 },
    { offset: 8 * mib, length: 4 * mib, filled: 4 * mib },
    { offset: 12 * mib, length: 4 * mib, filled: 0 },
  ];
  const r = pgMissingRanges(cells, 1, 8);
  assert.equal(r.total, 2);
  assert.equal(r.truncated, false);
  assert.deepEqual(r.spans.map((s) => [s.start, s.end]), [[4 * mib, 8 * mib], [12 * mib, 16 * mib]]);
  assert.equal(pgSpanText(r.spans[0]), '4.0 MiB–8.0 MiB（4.0 MiB）');
  // minBytes=8MiB ⇒ 两段 4MiB 都被过滤。
  assert.equal(pgMissingRanges(cells, 8 * mib, 8).total, 0);
  // 超过上限 ⇒ truncated 且 total 保留真实段数。
  const many = [];
  for (let i = 0; i < 12; i++) { many.push({ offset: i * 2 * mib, length: mib, filled: 0 }); }
  const capped = pgMissingRanges(many, 0, 8);
  assert.equal(capped.spans.length, 8);
  assert.equal(capped.total, 12);
  assert.equal(capped.truncated, true);
});

test('pgCachedSpans：partial 格只报实际填充字节（优先权威 spans）', () => {
  const mib = 1 << 20;
  const kib = 1 << 10;
  // 两格相邻；本应各 4 MiB，但只落了 256 KiB / 512 KiB。
  const cells = [
    { index: 0, offset: 0, length: 4 * mib, filled: 256 * kib, state: 'partial' },
    { index: 1, offset: 4 * mib, length: 4 * mib, filled: 512 * kib, state: 'partial' },
  ];
  assert.deepEqual(pgCachedSpans(cells), [
    { start: 0, end: 256 * kib },
    { start: 4 * mib, end: 4 * mib + 512 * kib },
  ]);

  // 服务端权威 spans 优先（位置精确）；**refs.offset 是物理内偏移**，绝不可当逻辑偏移用。
  const withRefs = [{
    index: 0, offset: 0, length: 4 * mib, filled: 512 * kib, state: 'partial',
    refs: [{ volume: 'v', path: 'blob', offset: 256 * kib, length: 256 * kib }],
  }];
  assert.deepEqual(pgCachedSpans(withRefs), [{ start: 0, end: 512 * kib }],
    '无权威 spans 时应退化为格前缀近似，而不是把 refs 当逻辑区间');
  assert.deepEqual(pgCachedSpans(withRefs, [{ start: 256 * kib, end: 512 * kib }]),
    [{ start: 256 * kib, end: 512 * kib }], '有权威 spans 时按其精确报告');

  // 不得等同按整格合并（旧行为）。
  assert.notDeepEqual(pgCachedSpans(cells), pgMergeSpans(cells, true));
});

test('pgMissingRanges：与已缓存区间互补（partial 格不重复计入缺失）', () => {
  const mib = 1 << 20;
  const cells = [
    { index: 0, offset: 0, length: 4 * mib, filled: 4 * mib, state: 'done' },
    // W1 只落 1 MiB 前缀 ⇒ 已缓存 4–5 MiB，缺失必须从 5 MiB 起（整格口径会从 4 MiB 起）。
    { index: 1, offset: 4 * mib, length: 4 * mib, filled: 1 * mib, state: 'partial' },
    { index: 2, offset: 8 * mib, length: 4 * mib, filled: 0, state: 'pending' },
  ];
  const cached = pgCachedSpans(cells);
  assert.deepEqual(cached, [{ start: 0, end: 5 * mib }]);
  const miss = pgMissingRanges(cells, 0, 8);
  assert.deepEqual(miss.spans, [{ start: 5 * mib, end: 12 * mib }]);
  // 互补性：任一字节要么在已缓存、要么在未缓存（不重叠、不遗漏）。
  assert.equal(
    cached.reduce((a, s) => a + (s.end - s.start), 0) +
      miss.spans.reduce((a, s) => a + (s.end - s.start), 0),
    12 * mib,
  );
});

test('pgCachedSpans：优先使用服务端权威 grid.spans（refs.offset 是物理偏移，不能当逻辑）', () => {
  const mib = 1 << 20;
  const cells = [{
    index: 0, offset: 0, length: 4 * mib, filled: 2 * mib, state: 'partial',
    // 物理内偏移 99 MiB —— 若客户端把它当逻辑偏移，会算出完全错误的区间。
    refs: [{ volume: 'v', path: 'blob', offset: 99 * mib, length: mib }],
  }];
  const spans = [{ start: mib, end: 2 * mib }];
  assert.deepEqual(pgCachedSpans(cells, spans), [{ start: mib, end: 2 * mib }]);
  // 未提供 spans 时才回退到 cells 推断（此时按格前缀）。
  assert.deepEqual(pgCachedSpans(cells), [{ start: 0, end: 2 * mib }]);
  // 缺失区间同样吃权威 spans：0–1 MiB 与 2–4 MiB。
  assert.deepEqual(pgMissingRanges(cells, 0, 8, spans).spans,
    [{ start: 0, end: mib }, { start: 2 * mib, end: 4 * mib }]);
});

test('pgWindowRangeText：窗口条目区间文案（缺字段标未知，不猜）', () => {
  assert.equal(pgWindowRangeText({ window: 3, part_off: 12582912, part_end: 16777216 }),
    'w3 [12.0 MiB,16.0 MiB)');
  // 缺任一字段 ⇒ 明确标「区间未知」，绝不显示成 w0 [0 B,0 B) 这类假值。
  assert.equal(pgWindowRangeText({ window_part: true }), '（区间未知）');
  assert.equal(pgWindowRangeText({ window: 0, part_off: 0 }), '（区间未知）');
  assert.equal(pgWindowRangeText(null), '');
});

test('pgClipText：长文本中间省略（保留头尾，便于辨认路径两端）', () => {
  // 不超长 ⇒ 原样返回（不做无意义省略）。
  assert.equal(pgClipText('s/ab/blob', 40), 's/ab/blob');
  // 超长 ⇒ 中间省略且总长不超过上限。
  const long = 'mydisk:s/pEvNBD4nAvkjpuI3/W17WJGXB5HilWpZL/ttHMY0AL4Gy7MlJ4/O3m2tnnYQVwsG1Li/ZTxoCMA0qGzGNYEA';
  const got = pgClipText(long, 40);
  assert.ok(got.length <= 40, got.length + ' ' + got);
  assert.ok(got.indexOf('…') > 0, got);
  assert.ok(got.slice(0, 6) === long.slice(0, 6), '应保留头部：' + got);
  assert.ok(got.slice(-8) === long.slice(-8), '应保留尾部：' + got);
  // 空/非字符串 ⇒ 安全返回空串（不渲染 "undefined"）。
  assert.equal(pgClipText(null, 10), '');
  assert.equal(pgClipText(undefined, 10), '');
});
