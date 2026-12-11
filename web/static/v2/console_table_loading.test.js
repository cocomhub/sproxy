// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console_table_loading.test.js 锁定「console 表格加载态」（此前是纯空白）。
//
// 缺陷（2026-12-05）：表格初始 tbody 为空且空态 `hidden` ⇒ 数据到达前**纯空白**，
// 与「确实没有数据」不可区分；失败时也可能残留「加载中…」的假象。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const dom = fs.readFileSync(path.join(__dirname, 'dom.js'), 'utf8');

test('卷表格加载时显示「加载中…」占位', () => {
  // 2026-12-11：实现上移到 `v2/dom.js`（9 个列表共用），console.js 只委托。
  assert.match(dom, /function showTableLoading\(tbody, cols\)/, '必须有加载态辅助函数（唯一实现）');
  assert.match(dom, /td\.textContent = '加载中…'/, '占位文案');
  assert.match(dom, /td\.colSpan = cols/, '占位必须跨全部列（否则表格错位）');
  assert.match(src, /showTableLoading\('v2-cs-volumes', 5\)/, '卷表格加载前必须放占位行');
});

test('加载失败必须清掉占位行（不留「加载中…」假象）', () => {
  const catchIdx = src.indexOf("banner('warn', errText(e, '卷加载')");
  assert.ok(catchIdx > 0, '找不到卷加载失败分支');
  const before = src.slice(Math.max(0, catchIdx - 200), catchIdx);
  assert.match(before, /clearTableBody\('v2-cs-volumes'\)/, '失败分支必须先清占位');
});
