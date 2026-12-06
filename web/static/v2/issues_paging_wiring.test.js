// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// issues_paging_wiring.test.js —— 事项表必须**真正使用**服务端分页（limit 是必需能力）。
//
// 背景（2026-12-05）：此前 UI 写着 `?limit=100` 但**服务端忽略它**（全量返回），
// 前端只能"渲染上限"掩盖问题。正确做法是把 limit 实现出来（服务端已支持 offset/limit/q），
// 前端按页请求 + 用服务端 `total` 渲染「第 X / Y 页」。
//
// 本门禁守**接线**（服务端单测守语义、e2e 守行为）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('请求带 limit 与 offset，且 q/status 一并下发（过滤与分页同侧）', () => {
  assert.match(src, /ISSUES_PAGE_SIZE = \d+/, '必须有页大小常量');
  assert.match(src, /'\/api\/issues\?limit=' \+ ISSUES_PAGE_SIZE/, '必须下发 limit');
  assert.match(src, /&offset=' \+ issues\.offset/, '必须下发 offset');
  assert.match(src, /&status=' \+ encodeURIComponent\(issues\.status\)/, 'status 走服务端');
  assert.match(src, /&q=' \+ encodeURIComponent\(issues\.q\)/, 'q 走服务端（前端过滤只能覆盖已取回子集）');
});

test('用服务端 total 渲染分页信息，不再依赖"渲染上限"掩盖', () => {
  assert.match(src, /issues\.total = \(body && typeof body\.total === 'number'\)/, 'total 必须来自响应');
  assert.match(src, /window\.v2i18n\.pagingText/, '分页文案由 i18n 提供（多段拼接无法翻译）');
  assert.ok(src.indexOf('ISSUES_RENDER_CAP') === -1, '渲染上限 hack 必须移除（已被服务端分页取代）');
});

test('导出走全量（limit=0），否则只导出当前页而提示承诺"含全部"', () => {
  assert.match(src, /'\/api\/issues\?limit=0'/, '导出必须取全量');
});

test('翻页/筛选变更回到第一页', () => {
  const hits = src.split('issues.offset = 0').length - 1;
  assert.ok(hits >= 2, '搜索与状态筛选都必须重置 offset（实际 ' + hits + ' 处）');
});
