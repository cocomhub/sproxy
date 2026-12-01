// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// toast.js 纯逻辑单测（node --test）；DOM 部分由 Playwright e2e 覆盖。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const core = require('./toast.js');

test('policy：失败常驻、告警 8s、其余 4s', () => {
  assert.deepStrictEqual(core.policy('bad'), { persist: true, ttl: 0, alert: true });
  assert.deepStrictEqual(core.policy('error'), { persist: true, ttl: 0, alert: true });
  assert.deepStrictEqual(core.policy('warn'), { persist: false, ttl: 8000, alert: false });
  assert.deepStrictEqual(core.policy('ok'), { persist: false, ttl: 4000, alert: false });
  assert.deepStrictEqual(core.policy('info'), { persist: false, ttl: 4000, alert: false });
  // 未知严重度按 info 处理（不因笔误变成常驻）。
  assert.deepStrictEqual(core.policy('nope'), { persist: false, ttl: 4000, alert: false });
  assert.deepStrictEqual(core.policy(undefined), { persist: false, ttl: 4000, alert: false });
});

test('mergeKey：同严重度同文案合并，不同维度不合并', () => {
  assert.strictEqual(core.mergeKey('bad', 'x'), core.mergeKey('bad', 'x'));
  assert.notStrictEqual(core.mergeKey('bad', 'x'), core.mergeKey('warn', 'x'));
  assert.notStrictEqual(core.mergeKey('bad', 'x'), core.mergeKey('bad', 'y'));
  // 缺省严重度归一为 info。
  assert.strictEqual(core.mergeKey('', 'x'), core.mergeKey('info', 'x'));
});

test('describe：重复次数 >1 才加 ×N', () => {
  assert.strictEqual(core.describe('失败', 1), '失败');
  assert.strictEqual(core.describe('失败', 3), '失败 ×3');
  assert.strictEqual(core.describe('失败', 0), '失败');
  assert.strictEqual(core.describe(null, 2), ' ×2');
});

test('planDrop：未达上限不撤', () => {
  assert.strictEqual(core.planDrop([{ kind: 'ok', seq: 1 }], 4).drop, null);
  assert.strictEqual(core.planDrop([], 4).drop, null);
  assert.strictEqual(core.planDrop(null, 4).drop, null);
});

test('planDrop：优先撤非常驻里最早的一条（常驻失败必须留住）', () => {
  const existing = [
    { kind: 'bad', seq: 1 },
    { kind: 'ok', seq: 2 },
    { kind: 'warn', seq: 3 }
  ];
  assert.strictEqual(core.planDrop(existing, 3).drop, 2);
});

test('planDrop：全部常驻时撤最早一条（保证最新失败可见）', () => {
  const existing = [
    { kind: 'bad', seq: 7 },
    { kind: 'bad', seq: 8 }
  ];
  assert.strictEqual(core.planDrop(existing, 2).drop, 7);
});

test('planDrop：limit<=0 回落默认上限', () => {
  const full = [];
  for (let i = 1; i <= core.MAX_VISIBLE; i++) { full.push({ kind: 'ok', seq: i }); }
  // limit 非法时用 MAX_VISIBLE ⇒ 已满，撤第一条非常驻。
  assert.strictEqual(core.planDrop(full, 0).drop, 1);
  assert.strictEqual(core.planDrop([{ kind: 'ok', seq: 1 }], 0).drop, null);
});
