// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// card_labels.test.js 锁定「窄屏卡片化表格的每格都要带列名」。
//
// 缺陷背景（2026-12-05）：`cards-narrow` 表格在 ≤760px 会变成卡片（thead 隐藏），
// 值前面的列名完全靠 `td[data-label]::before` 提供。缺 label 的列在手机上就是**一串裸值**，
// 用户不知道「1.2 GiB」是容量还是用量。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');

test('卷表每列都带 data-label（名称/类型/模式/容量/用量/状态）', () => {
  const src = read('volumes-console.js');
  // 用子串计数而不是正则（正则里 `'`/`()` 转义容易写错，首版就因此误报）。
  for (const label of ['名称', '类型', '模式', '容量', '用量', '状态']) {
    const needle = "setAttribute('data-label', '" + label + "')";
    assert.ok(src.split(needle).length - 1 >= 1, '卷表缺列名: ' + label);
  }
});

test('用户卷表带名称/类型列名（循环里按序设置）', () => {
  const src = read('volumes-console.js');
  assert.match(src, /i === 0 \? '名称' : '类型'/,
    '用户卷表两列必须分别标「名称」「类型」');
});

test('已完成的表不得回退（files-view 用 cell(label) / trash 显式设置）', () => {
  assert.match(read('files-view.js'), /if \(label\) \{ td\.setAttribute\('data-label', label\); \}/,
    'files-view 的 cell 辅助必须保留 label 逻辑');
  assert.match(read('trash.js'), /setAttribute\('data-label', '名称'\)/, '回收站名称列');
  assert.match(read('trash.js'), /setAttribute\('data-label', '卷'\)/, '回收站卷列');
});
