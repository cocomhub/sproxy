// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// loading_states.test.js：列表「加载中…」占位的统一契约（2026-12-11 实测）。
//
// 缺陷背景：表格首帧是**纯空白**（tbody 空 + 空态 hidden）⇒ 用户以为「没有数据」；
// 但若先渲染空态再渲染数据，慢网络下又会闪一下「暂无…」（shares/audit/notify 实测）。
// 此前只有控制台「卷」表有一份局部 `showTableLoading`，其余列表各自空白。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const dom = read('dom.js');
const consoleSrc = read('console.js');

test('唯一实现在 dom.js（showTableLoading / clearTableBody / loadingState）', () => {
  assert.match(dom, /function showTableLoading\(tbody, cols\)/);
  assert.match(dom, /function clearTableBody\(tbody\)/);
  assert.match(dom, /function loadingState\(tbody, emptyId, cols\)/);
  assert.match(dom, /showTableLoading: showTableLoading, clearTableBody: clearTableBody, loadingState: loadingState,/);
});

test('console.js 不再自带实现（只委托），避免第二份「加载中…」', () => {
  // 本地函数体内不得再拼 tbody/tr（那是实现，不是委托）。
  const seg = consoleSrc.slice(consoleSrc.indexOf('function showTableLoading('), consoleSrc.indexOf('function renderVolumes('));
  assert.ok(!/createElement\('tr'\)/.test(seg), 'console.js 不得再自建占位行');
  assert.match(seg, /d\.showTableLoading\(tbodyId, cols\)/);
  assert.match(seg, /d\.clearTableBody\(tbodyId\)/);
});

test('八个列表在 load 起始都接入 loadingState（tbody + 空态 id + 列数）', () => {
  const expect = [
    ['shares-console.js', "'v2-sh-body', 'v2-sh-empty', 6"],
    ['audit-console.js', "'v2-au-body', 'v2-au-empty', 6"],
    ['notify-console.js', "'v2-nt-body', 'v2-nt-empty', 6"],
    ['access-console.js', "'v2-ac-body', 'v2-ac-empty', 4"],
    ['volumes-console.js', "'v2-vl-body', 'v2-vl-empty', 7"],
    ['trash.js', "'v2-trash-body', 'v2-trash-empty-hint', 3"],
    ['console.js', "'v2-cs-tasks', 'v2-cs-tasks-empty', 6"],
    ['console.js', "'v2-cs-issues'"],
  ];
  expect.forEach(([file, needle]) => {
    assert.ok(read(file).includes(needle), `${file} 缺少 loadingState(${needle})`);
  });
});

test('轮询视图只在「还没有行」时放占位（否则每 5s 清空再填会闪）', () => {
  assert.match(dom, /if \(tb && !tb\.querySelector\('tr'\)\) \{ showTableLoading\(tb, cols\); \}/);
});

test('加载时必须隐藏空态（「加载中」与「暂无…」不能同时出现）', () => {
  assert.match(dom, /if \(emptyId\) \{\s*\n\s*var e = el\(emptyId\);\s*\n\s*if \(e\) \{ e\.hidden = true; \}/);
});

test('占位行必须可识别（data-loading），测试不能把「加载中…」当数据', () => {
  // 2026-12-11 实测：占位行是 <tr> ⇒ 12 个 e2e 的「等到某行出现」被立刻满足，读走「加载中…」。
  assert.match(dom, /tr\.setAttribute\('data-loading', '1'\);/);
});
