// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// tasks_server_filters.test.js —— 任务表的过滤/排序/分页必须在**服务端**（不假筛选）。
//
// 缺陷背景（2026-12-05）：此前只取 `limit=200`，q/status/卷/大小、排序、分页全在前端做 ——
// 任务一多，筛选与计数只对那 200 条成立（用户看到的是错误结论）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('请求带上分页 / 排序 / 全部筛选参数', () => {
  assert.match(src, /'\/api\/cloud\/tasks\?limit=' \+ tasks\.pageSize/, '按页请求');
  assert.match(src, /&offset=' \+ offset/, 'offset 下发');
  assert.match(src, /&sort=' \+ encodeURIComponent\(tasks\.sort\)/, '排序下发');
  assert.match(src, /&status=' \+ encodeURIComponent\(tasks\.status\)/, '状态下发');
  assert.match(src, /&vol=' \+ encodeURIComponent\(tasks\.vol\)/, '卷下发');
  assert.match(src, /sizeQuery\(tasks\.size\)/, '大小区间下发（含 unknown_size）');
});

test('不再在前端过滤/排序任务（那只能作用于已取回的一页）', () => {
  for (const fn of ['function filteredTasks', 'function taskMatches', 'function taskSortValue', 'function sizeMatches']) {
    assert.ok(src.indexOf(fn) === -1, '不得保留前端过滤/排序实现：' + fn);
  }
});

test('计数与页码来自服务端 total / volume_counts', () => {
  // total 来自响应；缺 total 时记 hasTotal=false（不编造「共 N 项」）。
  assert.match(src, /tasks\.hasTotal = !!\(body && typeof body\.total === 'number'\)/, 'total 来自响应');
  assert.match(src, /tasks\.total = tasks\.hasTotal \? body\.total : tasks\.items\.length/, 'total 走 hasTotal 分支');
  assert.match(src, /tasks\.volumeCounts = \(body && body\.volume_counts\)/, '卷计数来自响应');
  assert.match(src, /var counts = \{ '': tasks\.total \};/, '「全部卷」计数用服务端 total');
});
