// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// long_name_clip.test.js：长文件名/任务名单元格必须带 `clip`（超长内容换行，不撑宽表格）。
//
// 缺陷（2026-12-07，人工使用体验）：`.table td.clip` 样式早就存在，但**没有任何视图用过** ——
// 一个 200 字符的文件名会把整张表撑宽，右侧操作列被推出可视区。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
const filesView = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const table = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');

test('.clip 的定义存在（overflow-wrap: anywhere）', () => {
  assert.match(css, /\.table td\.clip \{ overflow-wrap: anywhere; word-break: break-word; \}/);
});

test('文件页名称单元格与任务名单元格都用上 clip', () => {
  // 名称单元格同时带 `name`（窄屏卡片布局按类名跨整行）。
  assert.match(filesView, /nameTd\.className = 'clip name';/);
  assert.match(table, /nameTd\.className = 'clip mono name';/);
});
