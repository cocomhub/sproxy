// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// count.js 单测（node --test）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const count = require('./count.js');

test('badge：未知（null/undefined）不显示数字 —— 不能当成 0', () => {
  for (const v of [null, undefined, '', NaN, -1, 'abc']) {
    const r = count.badge(v, { kind: 'files' });
    assert.strictEqual(r.kind, 'unknown', `${String(v)} 应判未知`);
    assert.strictEqual(r.show, false, `${String(v)} 不应显示数字（否则用户读成 0）`);
    assert.strictEqual(r.text, '');
  }
});

test('badge：已知 0 必须显示 0（与「未知」区分开）', () => {
  const r = count.badge(0, { kind: 'files' });
  assert.strictEqual(r.kind, 'known');
  assert.strictEqual(r.show, true);
  assert.strictEqual(r.text, '0');
});

test('badge：大数折叠为 N+，悬停给精确值', () => {
  const r = count.badge(1234);
  assert.strictEqual(r.text, '99+');
  assert.match(r.title, /1234 个/, '折叠会丢信息，必须用 title 补精确值');
  assert.strictEqual(count.badge(99).text, '99');
  assert.strictEqual(count.badge(100).text, '99+');
  const custom = count.badge(30, { max: 10 });
  assert.strictEqual(custom.text, '10+');
});

test('badge：未知时 title 说明原因（不让用户猜）', () => {
  assert.match(count.badge(null, { kind: 'files' }).title, /文件数尚未加载/);
  assert.match(count.badge(null, { kind: 'trash' }).title, /回收站/);
  assert.match(count.badge(null).title, /数量尚未加载/);
});

test('loaded：无 total 时必须写「已加载」，不能只写「N 条」', () => {
  const r = count.loaded({ loaded: 50, hasTotal: false });
  assert.strictEqual(r.text, '已加载 50 条');
  assert.ok(!/^50 条$/.test(r.text), '只写「50 条」会被读成总数');
  assert.match(r.title, /未获取到总数/);
});

test('loaded：有 total 时给出「已加载 N / 共 M」并说明剩余', () => {
  const r = count.loaded({ loaded: 50, total: 210, hasTotal: true });
  assert.strictEqual(r.text, '已加载 50 / 共 210 条');
  assert.match(r.title, /还有 160 条/);
  const all = count.loaded({ loaded: 210, total: 210, hasTotal: true });
  assert.match(all.title, /已全部加载/);
});

test('loaded：total 小于 loaded 视为不可信（按未知处理）', () => {
  const r = count.loaded({ loaded: 50, total: 10, hasTotal: true });
  assert.strictEqual(r.text, '已加载 50 条', '矛盾数据不能拿来当总数');
});

test('filtered：只统计已加载子集时必须标注 +', () => {
  const partial = count.filtered({ count: 3, meta: { hasTotal: true, loaded: 50, total: 210 } });
  assert.strictEqual(partial.text, '3+');
  assert.match(partial.title, /仅统计已加载/);
});

test('filtered：全部已加载时就是精确值', () => {
  const exact = count.filtered({ count: 3, meta: { hasTotal: true, loaded: 210, total: 210 } });
  assert.strictEqual(exact.text, '3');
  assert.strictEqual(exact.title, '');
});
