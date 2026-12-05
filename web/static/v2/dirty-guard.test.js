// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// dirty-guard.test.js —— 「异步回填不得冲掉用户输入」判据的唯一测试点。
//
// 三处消费方（files-inspector / config-console / settings）都指向本模块，
// 因此判据只在这里测一次；各视图只保留 e2e 行为断言。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./dirty-guard.js');

test('allowPrefill：干净且为空 ⇒ 允许（首次预填仍可用）', () => {
  assert.strictEqual(m.allowPrefill(false), true);
  assert.strictEqual(m.allowPrefill(false, { value: '' }), true);
  assert.strictEqual(m.allowPrefill(false, { prefilled: false }), true);
});

test('allowPrefill：用户改过 ⇒ 一律拒绝（核心回归）', () => {
  assert.strictEqual(m.allowPrefill(true), false);
  // 「用户清空后正在重输」时 value 为空，但 dirty 为真 ⇒ 仍拒绝。
  assert.strictEqual(m.allowPrefill(true, { value: '' }), false);
  assert.strictEqual(m.allowPrefill(true, { value: '{"a":1}' }), false);
});

test('allowPrefill：已预填过 ⇒ 拒绝（迟到响应不得改写）', () => {
  assert.strictEqual(m.allowPrefill(false, { prefilled: true }), false);
  assert.strictEqual(m.allowPrefill(false, { prefilled: true, value: '' }), false);
});

test('allowPrefill：框里已有内容 ⇒ 拒绝', () => {
  assert.strictEqual(m.allowPrefill(false, { value: '{}' }), false);
  assert.strictEqual(m.allowPrefill(false, { value: ' ' }), false);
});

test('allowPrefill：force 跳过全部判据（显式重新载入 / 保存后刷新）', () => {
  assert.strictEqual(m.allowPrefill(true, { force: true, value: 'x', prefilled: true }), true);
});

test('track：mark/reset/dirty 三态', () => {
  const g = m.track();
  assert.strictEqual(g.dirty(), false);
  g.mark();
  assert.strictEqual(g.dirty(), true);
  g.reset();
  assert.strictEqual(g.dirty(), false);
});
