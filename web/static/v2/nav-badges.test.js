// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./nav-badges.js');

test('badgeText：未知隐藏 / 0 显示 / 上限折叠', () => {
  assert.strictEqual(m.badgeText(null), '');
  assert.strictEqual(m.badgeText(undefined), '');
  assert.strictEqual(m.badgeText(-1), '');
  assert.strictEqual(m.badgeText('x'), '');
  assert.strictEqual(m.badgeText(0), '0');
  assert.strictEqual(m.badgeText(7), '7');
  assert.strictEqual(m.badgeText(99), '99');
  assert.strictEqual(m.badgeText(100), '99+');
  assert.strictEqual(m.badgeText(12345), '99+');
});

test('accountModel：匿名与已登录', () => {
  const anon = m.accountModel(null);
  assert.strictEqual(anon.anon, true);
  assert.strictEqual(anon.name, '匿名');
  assert.strictEqual(anon.initial, '?');

  const c = m.accountModel({ ak: 'EXAMPLE-access-key-01', entryID: 'k1' });
  assert.strictEqual(c.anon, false);
  assert.strictEqual(c.name, 'EXAMPL…');
  assert.strictEqual(c.initial, 'EX');
  assert.ok(c.sub.indexOf('k1') !== -1);

  // 短 AK 不截断；无 entryID 时副标题不回显空 Key。
  const short = m.accountModel({ ak: 'abc123', entryID: '' });
  assert.strictEqual(short.name, 'abc123');
  assert.strictEqual(short.sub, '已登录');
});

test('refreshAccount 用浏览器全局（回归：factory 闭包未定义 root ⇒ 永远匿名）', () => {
  const savedDoc = global.document;
  const savedSelf = global.self;
  const els = {};
  const mkEl = () => ({ textContent: '', setAttribute() {}, removeAttribute() {} });
  global.self = {
    sharedCreds: { loadCreds: () => ({ ak: 'EXAMPLE-access-key-01', entryID: 'k1' }) },
    sessionStorage: {},
  };
  global.document = {
    readyState: 'complete',
    addEventListener() {},
    querySelectorAll() { return []; },
    getElementById(id) { return els[id] || (els[id] = mkEl()); },
  };
  delete require.cache[require.resolve('./nav-badges.js')];
  try {
    const fresh = require('./nav-badges.js');
    fresh.refreshAccount();
    assert.strictEqual(els['v2-account-name'].textContent, 'EXAMPL…');
    assert.strictEqual(els['v2-account-initial'].textContent, 'EX');
  } finally {
    delete require.cache[require.resolve('./nav-badges.js')];
    global.document = savedDoc;
    global.self = savedSelf;
  }
});
