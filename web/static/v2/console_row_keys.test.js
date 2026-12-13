// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console_row_keys.test.js：行导航键（j/k/x/Enter）必须覆盖控制台任务表（不只文件页）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const kb = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');
const table = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');

test('activeRows 按当前页返回行集合（任务页用 data-task-id）', () => {
  assert.match(kb, /function activeRows\(\)/);
  // 2026-12-12：路由 → 行集合的映射收敛到 **listSpec()**（与全选/批量删除的能力声明同源），
  // activeRows 只做一次查询。行集合本身仍要覆盖 任务/事项/回收站/文件。
  assert.match(kb, /function listSpec\(\)/);
  assert.match(kb, /#\/transfer[\s\S]{0,80}rows: '#v2-cs-tasks tr\[data-task-id\]'/);
  assert.match(kb, /#\/console\/issues[\s\S]{0,80}rows: '#v2-cs-issues tr\[data-issue-id\]'/);
  assert.match(kb, /#\/trash[\s\S]{0,80}rows: '#v2-trash-body tr\[data-name\]'/);
  assert.match(kb, /rows: '#v2-file-body tr\[data-name\]'/);
  assert.match(kb, /var spec = listSpec\(\);\s*\n\s*return spec\.rows \? document\.querySelectorAll\(spec\.rows\) : \[\];/);
});

test('focusedRow / rowLabel 通用（不再写死 data-name）', () => {
  assert.match(kb, /function rowLabel\(r\)/);
  // `data-row-label` 优先：事项表用它播报「类型 + 路径」，而不是一串 uuid。
  assert.match(kb, /return r\.getAttribute\('data-row-label'\) \|\| r\.getAttribute\('data-name'\) \|\|/);
});

test('方向键 / Home / End 也能走行导航（只在已有键盘行时接管）', () => {
  // 只在 focusedRow() 存在时接管：没有行焦点时 ↑/↓ 必须留给页面滚动。
  assert.match(kb, /if \(\(ev\.key === 'ArrowDown' \|\| ev\.key === 'ArrowUp'\) && focusedRow\(\)\) \{/);
  assert.match(kb, /if \(\(ev\.key === 'Home' \|\| ev\.key === 'End'\) && focusedRow\(\)\) \{/);
  // 帮助面板必须能查到这两条（否则用户只知道 j/k）。
  assert.match(kb, /keys: 'j \/ k \/ ↑ \/ ↓'/);
  assert.match(kb, /keys: 'Home \/ End'/);
});

test('行焦点跨重渲染保留（轮询刷新不抹掉键盘位置）', () => {
  const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
  const dom = fs.readFileSync(path.join(__dirname, 'dom.js'), 'utf8');
  assert.match(dom, /function rowFocusKey\(tbody, attr\)/);
  assert.match(dom, /function setRowFocus\(tbody, attr, key\)/);
  // 任务表 / 事项表重建前后都要保住行键。
  // 2026-12-13：升级为「行 + 行内控件」捕获/恢复（只记行键会把焦点从按钮降级成整行）。
  assert.match(consoleSrc, /kDom\.captureRowFocus\(tbody, 'data-task-id'\)/);
  assert.match(consoleSrc, /kDom\.restoreRowFocus\(tbody, 'data-task-id', keepRow\)/);
  assert.match(consoleSrc, /iDomK\.captureRowFocus\(tbody, 'data-issue-id'\)/);
});

test('Enter 在任务页打开详情（data-task-detail 标记）', () => {
  assert.match(kb, /var detail = row\.querySelector\('\[data-task-detail\]'\);/);
  assert.match(table, /det\.setAttribute\('data-task-detail', '1'\);/);
  assert.match(table, /if \(t && t\.id\) \{ tr\.setAttribute\('data-task-id', String\(t\.id\)\); \}/);
});

test('快捷键作用域包含任务页（列表页判定收敛为 listSpec）', () => {
  // 2026-12-11：文件页 / 传输页 / 事项页 / 回收站统一走一处判定，
  // 避免「activeRows 有行、按键却不进分支」的静默失效。
  // 2026-12-12：判定从 `onList` 布尔升级为 `listSpec()`（同时声明全选/批量删除目标），
  // 键处理必须用**同一个** spec，不得再各写一份路由判断。
  assert.match(kb, /var spec = listSpec\(\);/);
  assert.match(kb, /if \(spec\.rows\) \{/);
  assert.ok(!/var onList =/.test(kb), '不得再保留第二份 onList 判定');
});
