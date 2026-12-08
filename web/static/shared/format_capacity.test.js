// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// format_capacity.test.js：容量 0 语义是「不限」，不得渲染成「0 B」。
//
// 缺陷（2026-12-07，人工使用体验）：控制台卷表此前直接 `formatSize(capacity)` ⇒ 不限容量的卷显示
// 「0 B」（读起来像容量已满/零容量），而卷面板显示「不限」—— 同一数据两种呈现，其中一种是误导。

const assert = require('node:assert/strict');
const path = require('node:path');
const test = require('node:test');

const fmt = require(path.join(__dirname, 'format.js'));

test('formatCapacity：<=0 / null / 非法 ⇒ 不限', () => {
  for (const v of [0, -1, null, undefined, NaN]) {
    assert.equal(fmt.formatCapacity(v), '不限', `formatCapacity(${v}) 必须是「不限」`);
  }
});

test('formatCapacity：正数走 formatSize（单位与精度一致）', () => {
  assert.equal(fmt.formatCapacity(1024), fmt.formatSize(1024));
  assert.equal(fmt.formatCapacity(1024 * 1024 * 1024), '1.00 GB');
});

test('formatSize 本身不变（0 仍是 0 B，供「已用」等真实零值使用）', () => {
  assert.equal(fmt.formatSize(0), '0 B');
});
