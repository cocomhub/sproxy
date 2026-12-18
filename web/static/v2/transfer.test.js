// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// transfer.test.js —— 传输页里**不依赖 DOM** 的纯函数行为（状态映射与载体文本）。
//
// 模块是 DOM 视图，node 下在 document 守卫处 early-return 并导出这些纯函数。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./transfer.js');

test('statusClass：完成/失败/取消 三态固定，其余一律 pill-info', () => {
  assert.strictEqual(m.statusClass('completed'), 'pill-ok');
  assert.strictEqual(m.statusClass('failed'), 'pill-bad');
  assert.strictEqual(m.statusClass('cancelled'), 'pill-mute');
  assert.strictEqual(m.statusClass('running'), 'pill-info');
  assert.strictEqual(m.statusClass(''), 'pill-info');
  assert.strictEqual(m.statusClass(undefined), 'pill-info');
});

test('syncStatusLabel：枚举翻中文；未知取值原样；空 ⇒ —', () => {
  assert.strictEqual(m.syncStatusLabel('pending'), '排队中');
  assert.strictEqual(m.syncStatusLabel('running'), '同步中');
  assert.strictEqual(m.syncStatusLabel('syncing'), '同步中'); // 与 running 同义
  assert.strictEqual(m.syncStatusLabel('completed'), '已完成');
  assert.strictEqual(m.syncStatusLabel('failed'), '失败');
  assert.strictEqual(m.syncStatusLabel('cancelled'), '已取消');
  assert.strictEqual(m.syncStatusLabel('weird'), 'weird');
  assert.strictEqual(m.syncStatusLabel(''), '—');
  assert.strictEqual(m.syncStatusLabel(undefined), '—');
});

test('carrierText：kind + transport + 载体计数（×N），全空 ⇒ —', () => {
  assert.strictEqual(m.carrierText({ kind: 'http', transport: 'tcp' }), 'http · tcp');
  assert.strictEqual(m.carrierText({ kind: 'http', carriers: { a: 2, b: 3 } }), 'http · a×2 b×3');
  assert.strictEqual(m.carrierText({ kind: 'quic' }), 'quic');
  assert.strictEqual(m.carrierText({ carriers: {} }), '—');   // 空载体对象不算一段
  assert.strictEqual(m.carrierText({}), '—');
});
