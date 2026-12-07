// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// batch_task_inflight.test.js：批量任务动作（重试所选 / 取消所选）必须防连点。
//
// 缺陷（2026-12-07，人工使用体验）：批量动作是多次写请求，连点跑两遍 ⇒ 第二批面对「已重试/已取消」
// 的任务逐项报错，被当成「假失败」（第一次其实成功了）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('两个批量按钮都接 inflightGuard（带处理中文案）', () => {
  assert.match(src, /inflightGuard\(bRetry, function \(\) \{\s*\n\s*return batchTasks\('retry'\);/);
  assert.match(src, /\}, \{ label: '重试中…' \}\)\);/);
  assert.match(src, /inflightGuard\(bCancel, function \(\) \{\s*\n\s*return batchTasks\('cancel'\);/);
  assert.match(src, /\}, \{ label: '取消中…' \}\)\);/);
});

test('inflightGuard 透传 opts；batchTasks 返回 Promise', () => {
  assert.match(src, /function inflightGuard\(btn, fn, opts\) \{/);
  assert.match(src, /window\.v2inflight\.guard\(btn, fn, opts\)/);
  assert.match(src, /return resolveSelectedTasks\(\)\.then\(function \(all\) \{\s*\n\s*return runBatchTasks\(kind, all\);/);
});
