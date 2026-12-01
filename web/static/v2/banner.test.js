// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// banner.js 单测（node --test）：用最小假元素验证四条语义。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const banner = require('./banner.js');

function fakeBox() {
  return {
    hidden: true,
    className: '',
    textContent: '',
    title: '',
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = v; },
    removeAttribute(k) { delete this.attrs[k]; delete this[k]; }
  };
}

test('show：有文案 ⇒ 可见 + 写入文本', () => {
  const b = fakeBox();
  banner.show(b, '加载失败');
  assert.strictEqual(b.hidden, false);
  assert.strictEqual(b.textContent, '加载失败');
  assert.strictEqual(b.className, 'banner');
});

test('show：空文案 ⇒ 隐藏并清空（含 title，防旧值残留）', () => {
  const b = fakeBox();
  banner.show(b, '出错', { kind: 'warn', tech: 'backend exploded' });
  banner.show(b, '');
  assert.strictEqual(b.hidden, true);
  assert.strictEqual(b.textContent, '');
  assert.strictEqual(b.title, undefined, '旧 title 必须清理，否则悬停还能看到上一条错误');
});

test('show：kind=warn ⇒ 追加 banner-warn 类', () => {
  const b = fakeBox();
  banner.show(b, '注意', { kind: 'warn' });
  assert.strictEqual(b.className, 'banner banner-warn');
  // 再渲染普通横幅必须**去掉** warn 类（否则样式残留）。
  banner.show(b, '正常');
  assert.strictEqual(b.className, 'banner');
});

test('show：tech 写 title；无 tech 时移除', () => {
  const b = fakeBox();
  banner.show(b, '加载失败', { tech: 'sync not configured' });
  assert.strictEqual(b.title, 'sync not configured');
  banner.show(b, '另一条失败');
  assert.strictEqual(b.title, undefined);
});

test('show：box 为空/null 不抛错（视图切换期间元素可能不存在）', () => {
  assert.doesNotThrow(() => banner.show(null, 'x'));
  assert.doesNotThrow(() => banner.show(undefined, 'x', { kind: 'warn' }));
});
