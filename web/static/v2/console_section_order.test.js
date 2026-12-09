// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console_section_order.test.js：控制台分区顺序只能有一个来源（导航 DOM），不得再手写清单。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const kb = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

test('keyboard.js 不得再有手写分区清单（按当前域从左栏 DOM 读）', () => {
  assert.ok(!/var CS_ORDER = \[/.test(kb), 'keyboard.js 里不得再定义 CS_ORDER 数组');
  assert.match(kb, /function sectionOrder\(\)/);
  // 两域左栏：按路由选 `#v2-sys-nav` 或 `#v2-cs-nav`，不再写死单栏。
  assert.match(kb, /#v2-sys-nav \[data-cs\]/);
  assert.match(kb, /#v2-cs-nav \[data-cs\]/);
  assert.match(kb, /var order = sectionOrder\(\);/);
});

test('Alt+←/→ 的循环长度取 DOM 顺序长度（覆盖全部分区）', () => {
  assert.match(kb, /selectSectionByIndex\(nextIndex\(cur, order\.length, delta\)\);/);
});

test('两域左栏合计 12 个分区项（控制台 3 + 系统 9；任务表已迁到传输页）', () => {
  const cs = (html.match(/id="v2-cs-nav"[\s\S]*?<\/nav>/)[0].match(/data-cs="/g) || []).length;
  const sys = (html.match(/id="v2-sys-nav"[\s\S]*?<\/nav>/)[0].match(/data-cs="/g) || []).length;
  assert.equal(cs, 3, `控制台左栏应为 3 项（概览/分享/事项），实际 ${cs}`);
  assert.equal(sys, 9, `系统左栏应为 9 项，实际 ${sys}`);
});
