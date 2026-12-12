// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// tasks_select_all.test.js：任务表的「全选」契约（含 Ctrl+A 的目标路由）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：
//   · 任务表**没有全选**（`#v2-cs-tasks-sel` 只是一个空的 muted span）；
//   · 在传输页按 `Ctrl+A`，keyboard.js 去点了**文件表**的隐藏复选框 `#v2-select-all`，
//     并播报「已全选」——用户以为选中了任务，实际一个都没选；
//   · 全选后批量按钮仍是灰的（渲染只重画表格，没有重算可用性）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const kb = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');

test('任务表表头有全选复选框（带范围说明与 24px 命中区）', () => {
  assert.match(html, /<label class="cb-hit"><input class="cb" id="v2-cs-tasks-all" type="checkbox" aria-label="全选当前页任务"><\/label>/);
});

test('全选三态由当前页任务计算，并说明范围（共 N 项）', () => {
  assert.match(consoleSrc, /function syncTaskSelectAll\(\)/);
  assert.match(consoleSrc, /all\.checked = list\.length > 0 && picked === list\.length;/);
  assert.match(consoleSrc, /all\.indeterminate = picked > 0 && picked < list\.length;/);
  assert.match(consoleSrc, /var tpl = '全选当前页任务（共 \{\{n\}\} 项）';/);
});

test('全选后要重算批量按钮可用性（否则按钮仍是灰的）', () => {
  const i = consoleSrc.indexOf("var bAll = el('v2-cs-tasks-all');");
  assert.ok(i > 0, '缺少全选绑定');
  const seg = consoleSrc.slice(i, i + 900);
  assert.match(seg, /renderTaskRows\(\);/, '需要重渲染行');
  assert.match(seg, /syncTaskActions\(\);/, '必须重算批量按钮');
});

test('Ctrl+A 按路由选目标表（传输页选任务，不再勾隐藏的文件表）', () => {
  // 2026-12-12：从「onTransfer 三元」升级为 listSpec 声明（回收站/事项页此前仍会勾隐藏文件表）。
  assert.match(kb, /var all = spec\.selectAll \? document\.getElementById\(spec\.selectAll\) : null;/);
  assert.match(kb, /document\.getElementById\(spec\.batchDelete\)/);
  // Delete 只在声明了批量删除的页生效（任务没有「删除所选」的批量语义）。
  assert.match(kb, /if \(spec\.batchDelete && \(ev\.key === 'Delete' \|\| ev\.key === 'Backspace'\)\)/);
});
