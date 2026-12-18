// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// confirm.test.js —— 通用对话框里**不依赖 DOM** 的纯函数（错误映射与依赖解析的降级路径）。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./confirm.js');

test('mapErr：v2err 未装配 ⇒ 回落原文（不吞错、不伪造结果）', () => {
  assert.strictEqual(m.mapErr(new Error('bad')), 'bad');
  assert.strictEqual(m.mapErr({ message: 'boom' }), 'boom');
  assert.strictEqual(m.mapErr('plain'), 'plain');           // 非对象：无 message ⇒ String(e)
  assert.strictEqual(m.mapErr(null), 'null');               // 如实字符串化，不静默成空
  assert.strictEqual(m.mapErr(undefined), 'undefined');
});

test('depOf：工具层与同名全局都不可得 ⇒ null（调用方据此降级）', () => {
  assert.strictEqual(m.depOf('err'), null);
  assert.strictEqual(m.depOf('focusTrap'), null);
  assert.strictEqual(m.depOf('not-registered'), null);
});
