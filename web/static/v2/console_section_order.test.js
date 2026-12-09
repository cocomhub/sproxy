// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console_section_order.test.js：控制台分区顺序只能有一个来源（导航 DOM），不得再手写清单。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const kb = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

test('keyboard.js 不得再有手写分区清单（会与实际导航漂移）', () => {
  assert.ok(!/var CS_ORDER = \[/.test(kb), 'keyboard.js 里不得再定义 CS_ORDER 数组');
  assert.match(kb, /function sectionOrder\(\)/);
  assert.match(kb, /document\.querySelectorAll\('#v2-cs-nav \[data-cs\]'\)/);
  assert.match(kb, /var name = sectionOrder\(\)\[idx\];/);
});

test('Alt+←/→ 的循环长度取 DOM 顺序长度（覆盖全部分区）', () => {
  assert.match(kb, /selectSectionByIndex\(nextIndex\(cur, order\.length, delta\)\);/);
});

test('导航里确有 13 个分区项（夹具前提）', () => {
  const n = (html.match(/data-cs="/g) || []).length;
  assert.equal(n, 13, `导航分区项应为 13，实际 ${n}`);
});
