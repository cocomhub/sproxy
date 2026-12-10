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
  // 任务表已迁到传输页（2026-12-09 片 4）：行导航在 `#/transfer` 生效。
  assert.match(kb, /if \(h\.indexOf\('#\/transfer'\) === 0\) \{ return document\.querySelectorAll\('#v2-cs-tasks tr\[data-task-id\]'\); \}/);
  // 事项表（2026-12-11）：25 行 × 2 个按钮 ⇒ 同一套行导航，别再靠 Tab 逐个摸。
  assert.match(kb, /if \(h\.indexOf\('#\/console\/issues'\) === 0\) \{ return document\.querySelectorAll\('#v2-cs-issues tr\[data-issue-id\]'\); \}/);
  assert.match(kb, /return document\.querySelectorAll\('#v2-file-body tr\[data-name\]'\);/);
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
  assert.match(consoleSrc, /kDom\.rowFocusKey\(tbody, 'data-task-id'\)/);
  assert.match(consoleSrc, /kDom\.setRowFocus\(tbody, 'data-task-id', keepRow\)/);
  assert.match(consoleSrc, /iDomK\.rowFocusKey\(tbody, 'data-issue-id'\)/);
});

test('Enter 在任务页打开详情（data-task-detail 标记）', () => {
  assert.match(kb, /var detail = row\.querySelector\('\[data-task-detail\]'\);/);
  assert.match(table, /det\.setAttribute\('data-task-detail', '1'\);/);
  assert.match(table, /if \(t && t\.id\) \{ tr\.setAttribute\('data-task-id', String\(t\.id\)\); \}/);
});

test('快捷键作用域包含任务页（列表页判定收敛为 onList）', () => {
  // 2026-12-11：文件页 / 传输页 / 事项页 / 回收站统一走 onList 判定，
  // 避免「activeRows 有行、按键却不进分支」的静默失效。
  assert.match(kb, /var onList = hNow\.indexOf\('#\/files'\) === 0 \|\| hNow\.indexOf\('#\/transfer'\) === 0/);
  assert.match(kb, /if \(onList\) \{/);
});
