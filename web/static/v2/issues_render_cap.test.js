// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// issues_render_cap.test.js —— 事项表「显式渲染上限」（不静默截断）。
//
// 缺陷背景（2026-12-05）：`/api/issues` **不支持 limit**（服务端一次性返回全部 + total），
// 但 v2 一直请求 `?limit=100` —— 读代码的人会以为被截断，实际服务端忽略它、全量返回；
// 而渲染层又没有上限 ⇒ 上千条事项时每次刷新重建全部 `<tr>`（主线程卡顿）。
//
// 正确形态：**别写无效参数**；渲染层设上限，且**显式告知**（静默截断＝「假全选/假搜索」同族缺陷）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('请求不再带无效的 limit 参数（服务端不支持）', () => {
  assert.ok(src.indexOf("'/api/issues?limit=") === -1,
    '`/api/issues` 不支持 limit，写它只会误导读者');
  assert.match(src, /api\.json\('GET', '\/api\/issues'\)/, '必须请求全量');
});

test('渲染上限与提示文案字面量保持一致', () => {
  const m = /var ISSUES_RENDER_CAP = (\d+);/.exec(src);
  assert.ok(m, '必须有 ISSUES_RENDER_CAP 常量');
  const cap = m[1];
  // 文案里写的是字面量（i18n 整串查表，不能拼接）⇒ 两处必须同步，否则提示与实际不符。
  assert.ok(src.indexOf('仅显示前 ' + cap + ' 条') !== -1,
    '提示文案里的数字必须等于 ISSUES_RENDER_CAP（实际常量 ' + cap + '）');
});

test('超限时只渲染前 N 条并显示提示条；未超限时隐藏提示', () => {
  assert.match(src, /if \(total > ISSUES_RENDER_CAP\) \{ shown = items\.slice\(0, ISSUES_RENDER_CAP\); \}/,
    '超限必须切片');
  assert.match(src, /cap\.hidden = false;/, '超限必须显示提示条');
  assert.match(src, /cap\.hidden = true;/, '未超限必须隐藏提示条');
});
