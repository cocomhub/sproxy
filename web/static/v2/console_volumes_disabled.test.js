// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console_volumes_disabled.test.js 锁定「v2 控制台必须显示装配失败的用户卷」。
//
// 生产实测（2026-12-05）：用户卷 `vault` 因与 `baidu` 争 `mydisk:s` 装配失败，它**不在**
// `GET /api/volumes` 里（没有运行时实例）⇒ 控制台卷列表完全看不到，运维只会以为「卷不存在」。
// 修法：额外拉 `/api/volumes/user`，把 `state=disabled` 的作为「不可用」行渲染。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('v2 卷列表拉取用户卷并渲染 disabled 行', () => {
  assert.match(src, /api\.json\('GET', '\/api\/volumes\/user'\)/, '必须额外拉 /api/volumes/user');
  assert.match(src, /v\.state === 'disabled'/, '必须筛选装配失败的卷');
  assert.match(src, /pill-warn/, '必须用警示样式标注不可用');
  assert.match(src, /v\.reason/, '必须展示失败原因');
  // 只有禁用卷时不能说「没有卷」（空态判据必须计入 disabled 行）。
  assert.match(src, /list\.length \+ disabled\.length > 0/, '空态判据必须计入 disabled 行');
});

test('用户卷请求失败不得影响主卷列表', () => {
  assert.match(src, /api\.json\('GET', '\/api\/volumes\/user'\)\.catch\(function \(\) \{ return null; \}\)/,
    '用户卷请求必须有 catch 兜底');
});
