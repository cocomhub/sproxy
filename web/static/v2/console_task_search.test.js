// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console_task_search.test.js 锁定「任务搜索下推服务端」。
//
// 缺陷（2026-12-05）：任务列表只取 `limit=200`，搜索却是**前端本地过滤** ⇒ 更早的任务永远
// 搜不到，UI 却显示「检索」（假搜索）。搜索必须作为 `q` 参数下发，由服务端在全量上过滤。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('loadTasks 把 q 下推给服务端（并带分页/排序）', () => {
  // 2026-12-05 重做：列表请求改为**分页 + 排序 + 全量过滤**，不再固定 `limit=200`。
  assert.match(src, /'\/api\/cloud\/tasks\?limit=' \+ tasks\.pageSize/, '必须按页请求');
  assert.match(src, /&sort=' \+ encodeURIComponent\(tasks\.sort\)/, '排序下推服务端');
  assert.match(src, /\('&q=' \+ encodeURIComponent\(tasks\.q\)\)/, 'q 必须编码后下发');
});

test('搜索输入有节流（逐键请求会打满服务端）', () => {
  assert.match(src, /setTimeout\(function \(\) \{\s*qTimer = null;\s*loadTasks\(\);/, '输入抖动后重新拉取');
  assert.match(src, /clearTimeout\(qTimer\)/, '连续输入必须重置计时器');
});
