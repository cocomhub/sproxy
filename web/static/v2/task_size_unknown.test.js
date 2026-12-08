// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// task_size_unknown.test.js：任务大小 <=0 是「未知」，不是「0 B」。
//
// 缺陷（2026-12-07，人工使用体验）：服务端 `TotalSize<=0` = 大小未知（还没拿到响应头），
// 而任务表直接 formatSize ⇒ 显示「0 B」，用户会以为文件是空的。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('大小单元格：<=0 显示未知，>0 才格式化', () => {
  assert.match(src, /szTd\.textContent = \(t\.total_size > 0\) \? \(fmt \? fmt\.formatSize\(t\.total_size\) : '—'\) : '未知';/);
});

test('「未知」在词典里（i18n 门禁）', () => {
  assert.match(dict, /"未知": "Unknown"/);
});
