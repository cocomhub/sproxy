// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// more_menu_keyboard.test.js：窄屏「更多」菜单的键盘契约（role=menu 的基本期待）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');

test('toggle 上 ↓/↑ 展开并把焦点送进菜单', () => {
  assert.match(src, /if \(e\.key !== 'ArrowDown' && e\.key !== 'ArrowUp'\) \{ return; \}/);
  assert.match(src, /moreWrap\.classList\.add\('open'\);/);
  assert.match(src, /focusItem\(e\.key === 'ArrowDown' \? 0 : -1\);/);
});

test('菜单内 ↑/↓/Home/End 在**可用项**间移动（禁用项跳过）', () => {
  assert.match(src, /return b && !b\.disabled && !b\.hidden;/);
  assert.match(src, /if \(e\.key === 'Home'\) \{ e\.preventDefault\(\); focusItem\(0\); return; \}/);
  assert.match(src, /if \(e\.key === 'End'\) \{ e\.preventDefault\(\); focusItem\(-1\); return; \}/);
});

test('toggle 的按键不被 wrap 处理器重复处理（否则一次 ↓ 跳两项）', () => {
  assert.match(src, /if \(e\.target === moreToggle\) \{ return; \}/);
});
