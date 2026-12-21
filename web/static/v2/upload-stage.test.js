// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./upload-stage.js');

test('mapStage：encrypt 阶段映射字节与百分比', () => {
  const got = m.mapStage({ stage: 'encrypt', encrypt_done: 30, encrypt_total: 100 });
  assert.deepStrictEqual(got, { stage: 'encrypt', done: 30, total: 100, pct: 30 });
});

test('mapStage：remote 阶段读取 remote_* 而非 encrypt_*', () => {
  const got = m.mapStage({ stage: 'remote', remote_done: 7, remote_total: 50, encrypt_done: 100, encrypt_total: 100 });
  assert.deepStrictEqual(got, { stage: 'remote', done: 7, total: 50, pct: 14 });
});

test('mapStage：未知 / 缺失阶段返回 null（不编造）', () => {
  assert.strictEqual(m.mapStage(null), null);
  assert.strictEqual(m.mapStage({}), null);
  assert.strictEqual(m.mapStage({ stage: 'bogus', encrypt_done: 1, encrypt_total: 2 }), null);
});

test('mapStage：total 缺失/0 不给百分比，非法值归零、百分比钳制 0..100', () => {
  assert.deepStrictEqual(m.mapStage({ stage: 'encrypt', encrypt_done: 5 }), { stage: 'encrypt', done: 5, total: 0, pct: null });
  assert.deepStrictEqual(m.mapStage({ stage: 'encrypt', encrypt_done: -3, encrypt_total: '10' }), { stage: 'encrypt', done: 0, total: 10, pct: 0 });
  assert.deepStrictEqual(m.mapStage({ stage: 'remote', remote_done: 99, remote_total: 10 }), { stage: 'remote', done: 99, total: 10, pct: 100 });
});
