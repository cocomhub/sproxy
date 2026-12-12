// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// keyboard_lists.test.js：行导航页的「能力按路由分派」与选择反馈。
//
// 缺陷（2026-12-12 真实浏览器实测，两条）：
//  1. 进回收站按 Ctrl+A ⇒ 勾中的是**隐藏的文件表全选**并播报「已全选」（回收站只有 1 行）；
//  2. 进回收站按 Delete ⇒ 弹出「删除所选？」—— 删的却是**文件页里选中的文件**
//     （用户在回收站页按 Delete 的直觉是删当前这一项）。事项页同样受影响。
//  根因：旧代码只判「是不是列表」，全选/批量删除的目标恒指文件表的
//  `#v2-select-all` / `#v2-batch-delete`。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');
const focusTrap = fs.readFileSync(path.join(__dirname, 'focus-trap.js'), 'utf8');

function fnBody(name) {
  const i = src.indexOf('function ' + name + '(');
  assert.ok(i > 0, `找不到 ${name}`);
  // 取到下一个顶层 `\n  function ` 或 `\n  var ` 为止（够用：本文件函数间无嵌套同层声明）。
  const rest = src.slice(i);
  const end = rest.search(/\n  (?:function |var |\/\*\*)/);
  return end > 0 ? rest.slice(0, end) : rest;
}

test('listSpec：全选/批量删除的目标由当前路由声明（不再恒指文件表）', () => {
  const body = fnBody('listSpec');
  // 四个路由各自的能力
  assert.match(body, /#\/transfer[\s\S]*?selectAll: 'v2-cs-tasks-all', batchDelete: null/,
    '传输页：有全选、无批量删除');
  assert.match(body, /#\/console\/issues[\s\S]*?selectAll: null, batchDelete: null/,
    '事项表：既无全选也无批量删除');
  assert.match(body, /#\/trash[\s\S]*?selectAll: null, batchDelete: null/,
    '回收站：既无全选也无批量删除');
  assert.match(body, /selectAll: 'v2-select-all', batchDelete: 'v2-batch-delete'/, '文件页：两者都有');
});

test('onKeyDown：Ctrl+A 与 Delete 都从 listSpec 取目标', () => {
  const body = fnBody('onKeyDown');
  assert.match(body, /var all = spec\.selectAll \? document\.getElementById\(spec\.selectAll\) : null;/,
    'Ctrl+A 目标必须来自 spec.selectAll');
  assert.match(body, /if \(spec\.batchDelete && \(ev\.key === 'Delete'/, 'Delete 只在声明了批量删除的页生效');
  assert.match(body, /document\.getElementById\(spec\.batchDelete\)/, 'Delete 目标必须来自 spec.batchDelete');
  assert.ok(!/getElementById\('v2-select-all'\)/.test(body), 'onKeyDown 里不得再硬编码文件表全选');
  assert.ok(!/getElementById\('v2-batch-delete'\)/.test(body), 'onKeyDown 里不得再硬编码文件表批量删除');
});

test('activeRows 与能力判定共用 listSpec（一处声明，避免漂移）', () => {
  const body = fnBody('activeRows');
  assert.match(body, /var spec = listSpec\(\);/, 'activeRows 必须走 listSpec');
  assert.ok(!/#\/trash/.test(body), '行集合不得再在 activeRows 里各写一份路由判断');
});

test('没有选择语义的表按 x 必须有反馈（不得静默无反应）', () => {
  const body = fnBody('toggleRowSelection');
  assert.match(body, /say\('当前列表不支持选择'\)/, '无 .cb 时必须播报说明');
});

test('命令面板选项不进 Tab 序列（combobox 模式）', () => {
  assert.match(src, /row\.tabIndex = -1;/, 'option 行必须 tabIndex=-1');
  // 仅设置 tabIndex 不够：陷阱的 FOCUSABLE 里 `button:not([disabled])` 会把它们算进来。
  assert.match(focusTrap, /n\.getAttribute\('tabindex'\) === '-1'\) \{ return false; \}/,
    'focus-trap 必须把 tabindex="-1" 排除出 Tab 序列');
});

test('/ 优先聚焦本页搜索框（data-page-search），没有才回落文件页', () => {
  const body = fnBody('focusSearch');
  assert.match(body, /querySelectorAll\('\[data-page-search\]'\)/, '必须先找本页声明的搜索框');
  assert.ok(body.indexOf('[data-page-search]') < body.indexOf("goRoute('files')"),
    '本页有搜索框时不得跳走');
});

test('帮助清单覆盖已实现的键且作用域准确', () => {
  const seg = src.slice(src.indexOf('var SHORTCUTS = ['), src.indexOf('];', src.indexOf('var SHORTCUTS = [')));
  assert.match(seg, /← \/ → \/ Home \/ End/, '抽屉页签箭头必须出现在帮助里');
  assert.match(seg, /全选当前页（文件 \/ 任务）/, 'Ctrl+A 的作用域说明要与实现一致');
  assert.match(seg, /仅文件页/, 'Delete 必须注明仅文件页');
  assert.match(seg, /聚焦当前页的搜索\/筛选框/, '/ 的作用域说明要与实现一致');
});
