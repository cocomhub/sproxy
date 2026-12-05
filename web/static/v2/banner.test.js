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

// fakeDocBox 支持 appendChild（retry 按钮路径用），其余同 fakeBox。
function fakeDocBox() {
  const b = fakeBox();
  b.children = [];
  b.appendChild = function (n) { b.children.push(n); return n; };
  // 最小假 document：只实现 createElement（banner 用 ownerDocument 取，不依赖全局）。
  b.ownerDocument = {
    createElement(tag) {
      return {
        tag, type: '', textContent: '', className: '', style: {},
        listeners: {},
        addEventListener(ev, fn) { this.listeners[ev] = fn; },
        click() { if (this.listeners.click) { this.listeners.click(); } }
      };
    }
  };
  return b;
}

test('show：带 retry ⇒ 追加「重试」按钮，点击后调用回调并清空', () => {
  const b = fakeDocBox();
  let clicked = 0;
  banner.show(b, '卷列表读取失败', { kind: 'warn', retry: () => { clicked += 1; } });
  assert.strictEqual(b.hidden, false);
  // 文案仍以 textContent 写入（防 XSS），不是 innerHTML。
  assert.strictEqual(b.children.length, 2);
  assert.strictEqual(b.children[0].textContent, '卷列表读取失败');
  const btn = b.children[1];
  assert.strictEqual(btn.textContent, '重试');
  assert.strictEqual(btn.type, 'button');
  btn.click();
  assert.strictEqual(clicked, 1, '点击重试必须调用回调');
  assert.strictEqual(b.hidden, true, '点击后先隐藏横幅');
});

test('show：不带 retry ⇒ 行为不变（只有文本）', () => {
  const b = fakeDocBox();
  banner.show(b, '保存失败', { kind: 'warn' });
  assert.strictEqual(b.textContent, '保存失败');
  assert.strictEqual(b.children.length, 0, '不带 retry 时不得追加任何子元素');
});

test('show：kind="error" 与 "warn" 同属警示（样式 + assertive）', () => {
  // 各视图历史上有两种写法（'warn' / 'error'）；若只认 warn，`kind:'error'` 的失败提示
  // 会渲染成普通中性横幅且 aria-live=polite（读屏不打断）—— 实测 transfer/files-view 都传 'error'。
  for (const kind of ['warn', 'error']) {
    const b = fakeBox();
    banner.show(b, '加载失败', { kind });
    assert.strictEqual(b.className, 'banner banner-warn', kind + ' 必须有警示样式');
    assert.strictEqual(b.attrs['aria-live'], 'assertive', kind + ' 必须 assertive');
  }
  const neutral = fakeBox();
  banner.show(neutral, '已加载', { kind: 'info' });
  assert.strictEqual(neutral.className, 'banner');
  assert.strictEqual(neutral.attrs['aria-live'], 'polite');
});
