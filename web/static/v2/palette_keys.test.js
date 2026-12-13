// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// palette_keys.test.js：命令面板的键盘闭环（Home/End + 关闭后焦点不丢给 body）。
//
// 缺陷（2026-12-13 浏览器实测）：① 只有 ↑↓，长列表要按十几次才到末端；② Ctrl+K 打开后按 Esc，
// `restore` 是 `<body>` ⇒ focus() 静默失败，焦点掉到 body，Tab 从页首重走。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');

test('命令面板支持 Home/End 跳首末项', () => {
  const start = src.indexOf('function onKeyDown');
  assert.ok(start > 0, '缺少 onKeyDown');
  const seg = src.slice(start, start + 2600);
  assert.match(seg, /ev\.key === 'Home'/, 'Home');
  assert.match(seg, /ev\.key === 'End'/, 'End');
  assert.match(seg, /palette\.index = Math\.max\(0, palette\.items\.length - 1\)/, 'End 定位末项');
});

test('关闭面板时焦点有兜底目标（body/已卸载/不可见 ⇒ 命令按钮）', () => {
  const seg = src.slice(src.indexOf('function closePalette()'), src.indexOf('function closePalette()') + 900);
  assert.match(seg, /target !== document\.body/, '必须排除 body');
  assert.match(seg, /el\('v2-cmdk-open'\)/, '兜底到命令按钮');
  assert.match(seg, /palette\.restore = null/, '用后清空，避免下次误用旧引用');
});
