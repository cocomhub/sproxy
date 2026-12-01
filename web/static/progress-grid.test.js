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
