// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// batch_result_summary.test.js：批量写操作的**逐项结果**必须说清「哪几项失败、为什么」。
//
// 缺陷（2026-12-13 浏览器实测）：批量重命名部分失败时只 toast「重命名成功 1/2」——
// 用户知道有一项没过，却不知道是哪一项、什么原因。
//
// 附带锁一个真实的踩坑：调用方曾用 `var ops = items.map(...)` 做局部变量，
// **遮蔽**了模块级的 `ops`（`window.v2ops`），导致 `ops.batchFailSummary` 变成
// 「数组没有该方法」——整个批量重命名直接失败（浏览器实测）。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const actions = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
const ops = require('./files-ops.js');

test('批量重命名用 batchFailSummary 汇总逐项结果', () => {
  assert.match(actions, /var sum = ops\.batchFailSummary\(results, 3\);/);
  assert.match(actions, /重命名 \{\{ok\}\}\/\{\{total\}\} 项成功，\{\{n\}\} 项失败/);
  assert.match(actions, /var head = sum\.failed\.join\('；'\)/, '失败清单要进气泡/title');
});

test('调用方不得用 `ops` 做局部变量（会遮蔽 window.v2ops）', () => {
  // 允许 `var ops = window.v2ops`（模块级别名）；禁止函数内的 `var ops = …` 其它赋值
  const bad = actions.split('\n').filter((ln) => /var ops\s*=/.test(ln) && !/window\.v2ops/.test(ln));
  assert.deepStrictEqual(bad, [], '这些行重新声明了局部 ops（遮蔽模块级别名）:\n' + bad.join('\n'));
});

test('batchFailSummary 的语义（成功数/失败清单/余量）', () => {
  const r = ops.batchFailSummary([
    { filename: 'a.txt', success: true },
    { filename: 'b.txt', success: false, message: '目标已存在' },
  ]);
  assert.strictEqual(r.total, 2);
  assert.strictEqual(r.ok, 1);
  assert.deepStrictEqual(r.failed, ['b.txt（目标已存在）']);
});
