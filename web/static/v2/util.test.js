// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// util.js 单测（node --test）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const util = require('./util.js');

test('configure 后可取到依赖', () => {
  util.reset();
  const t = () => {};
  util.configure({ toast: t });
  assert.strictEqual(util.dep('toast'), t);
  assert.strictEqual(util.has('toast'), true);
});

test('未配置时回落到同名全局（兼容旧加载顺序）', () => {
  util.reset();
  global.window = { v2toast: 'legacy-toast' };
  try {
    assert.strictEqual(util.dep('toast'), 'legacy-toast');
  } finally {
    delete global.window;
  }
});

test('既未配置也无全局 ⇒ 返回 null（调用方降级，不抛错）', () => {
  util.reset();
  assert.strictEqual(util.dep('toast'), null);
  assert.strictEqual(util.has('toast'), false);
  assert.doesNotThrow(() => util.dep('nonexistent'));
});

test('configure 覆盖已配置值（幂等）', () => {
  util.reset();
  util.configure({ err: 'a' });
  util.configure({ err: 'b' });
  assert.strictEqual(util.dep('err'), 'b');
});

test('configure 忽略空值（不会把已有依赖清成 null）', () => {
  util.reset();
  util.configure({ toast: 'x' });
  util.configure({ toast: null, err: undefined });
  assert.strictEqual(util.dep('toast'), 'x', '空值不应覆盖已有依赖');
});

test('LEGACY 表是唯一的事实源（新增依赖必须登记）', () => {
  // 2026-12-13：新增 `inflight`（dom 的 inflightGuard 委托经 dep 取，不直连其它工具全局）。
  assert.deepStrictEqual(Object.keys(util.LEGACY).sort(), ['banner', 'err', 'focusTrap', 'inflight', 'toast']);
});
