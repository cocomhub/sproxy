// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// sort_aria.test.js：可排序表头的 aria-label 必须动态描述「按下会怎样」+ aria-sort 表达当前状态。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');

test('未激活 ⇒ 「按X升序排序」；激活 ⇒ 「X当前升序/降序，按下改为…」', () => {
  assert.match(src, /if \(!active\) \{ label = '按' \+ col \+ '升序排序'; \}/);
  assert.match(src, /else if \(desc\) \{ label = col \+ '当前降序，按下改为升序'; \}/);
  assert.match(src, /else \{ label = col \+ '当前升序，按下改为降序'; \}/);
  assert.match(src, /th\.setAttribute\('aria-label', label\);/);
});

test('aria-sort 仍按 active/order 设置（状态与动作分开表达）', () => {
  assert.match(src, /th\.setAttribute\('aria-sort', active \? \(desc \? 'descending' : 'ascending'\) : 'none'\);/);
});
