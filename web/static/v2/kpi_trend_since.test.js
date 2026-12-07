// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// kpi_trend_since.test.js —— 「近 1 小时失败」必须由**服务端**按时间过滤并用 total 计数。
//
// 缺陷（2026-12-06）：此前取 `limit=200` 再在前端按 updated_at 过滤 ⇒ 失败任务超过 200 条时
// 这个 KPI **少算**，而它正是"要不要立刻处理"的判据（呈现 ≠ 实际）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('趋势请求带 since（服务端按 UpdatedAt 过滤）', () => {
  assert.match(src, /'\/api\/cloud\/tasks\?status=failed&since=' \+ since/, '必须下发 since');
  assert.match(src, /var since = Math\.floor\(\(Date\.now\(\) - 3600 \* 1000\) \/ 1000\)/, 'since 应是 unix 秒');
});

test('计数用服务端 total，不再在前端 filter 计数', () => {
  assert.match(src, /var n = \(body && typeof body\.total === 'number'\) \? body\.total : 0/, '用 total');
  assert.ok(src.indexOf(".filter(function (t) {\n          var ts = Date.parse(t.updated_at") === -1,
    '不得保留前端时间过滤计数（那只能数已取回的一页）');
});
