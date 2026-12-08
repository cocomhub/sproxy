// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./format.js');

test('formatSize：0/边界/单位/非法', () => {
  assert.strictEqual(m.formatSize(0), '0 B');
  assert.strictEqual(m.formatSize(1023), '1023 B');
  assert.strictEqual(m.formatSize(1024), '1.00 KB');
  assert.strictEqual(m.formatSize(1536), '1.50 KB');
  assert.strictEqual(m.formatSize(5 * 1024 ** 3), '5.00 GB');
  assert.strictEqual(m.formatSize(2 * 1024 ** 4), '2.00 TB');
  assert.strictEqual(m.formatSize(-1), '—');
  assert.strictEqual(m.formatSize(null), '—');
  assert.strictEqual(m.formatSize('x'), '—');
});

test('formatTime：UnixNano 与毫秒都识别，0/非法为 —', () => {
  assert.strictEqual(m.formatTime(0), '—');
  assert.strictEqual(m.formatTime(NaN), '—');
  const d = new Date(2026, 10, 24, 9, 5, 0);
  const now = new Date(2026, 11, 1, 0, 0, 0).getTime();   // 同年 ⇒ 省年份
  assert.strictEqual(m.formatTime(d.getTime() * 1e6, now), '11-24 09:05');
  assert.strictEqual(m.formatTime(d.getTime(), now), '11-24 09:05');
});

test('formatTime：跨年必须带年份（否则几年的归档都显示同一串 MM-DD HH:mm）', () => {
  const d = new Date(2019, 10, 24, 9, 5, 0);
  const now = new Date(2026, 0, 2, 0, 0, 0).getTime();
  assert.strictEqual(m.formatTime(d.getTime(), now), '2019-11-24 09:05');
  // 未来（时钟偏差）同样带年份，不静默省略。
  const future = new Date(2027, 4, 6, 7, 8, 0);
  assert.strictEqual(m.formatTime(future.getTime(), now), '2027-05-06 07:08');
});
