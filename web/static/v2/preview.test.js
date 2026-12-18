// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// preview.test.js —— 预览模块里**不依赖 DOM** 的纯函数（扩展名判定）。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./preview.js');

test('ext：取最后一个点之后的扩展名并小写', () => {
  assert.strictEqual(m.ext('photo.PNG'), '.png');
  assert.strictEqual(m.ext('archive.tar.GZ'), '.gz');   // 多段后缀取最后一段
  assert.strictEqual(m.ext('name.js'), '.js');
});

test('ext：无点 / 空 / null 一律空串（不编造类型）', () => {
  assert.strictEqual(m.ext('Makefile'), '');
  assert.strictEqual(m.ext(''), '');
  assert.strictEqual(m.ext(null), '');
  assert.strictEqual(m.ext(undefined), '');
});

test('ext：点在前导或末尾按字面返回（不特殊处理，调用方自行判空）', () => {
  // `.bashrc`：点在 0 位 ⇒ 本函数原样返回 `.bashrc`（去隐藏文件语义不在此函数职责内）。
  assert.strictEqual(m.ext('.bashrc'), '.bashrc');
  assert.strictEqual(m.ext('name.'), '.');
});
