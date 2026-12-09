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
  assert.match(kb, /return document\.querySelectorAll\('#v2-file-body tr\[data-name\]'\);/);
});

test('focusedRow / rowLabel 通用（不再写死 data-name）', () => {
  assert.match(kb, /function rowLabel\(r\)/);
  assert.match(kb, /return r\.getAttribute\('data-name'\) \|\| r\.getAttribute\('data-task-id'\) \|\| '';/);
});

test('Enter 在任务页打开详情（data-task-detail 标记）', () => {
  assert.match(kb, /var detail = row\.querySelector\('\[data-task-detail\]'\);/);
  assert.match(table, /det\.setAttribute\('data-task-detail', '1'\);/);
  assert.match(table, /if \(t && t\.id\) \{ tr\.setAttribute\('data-task-id', String\(t\.id\)\); \}/);
});

test('快捷键作用域包含任务页', () => {
  assert.match(kb, /\(window\.location\.hash \|\| ''\)\.indexOf\('#\/transfer'\) === 0\) \{/);
});
