// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// files_batch_explain.test.js：文件页三个批量按钮置灰时必须说明原因（与上传入口同一纪律）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('未选中 ⇒ 三个批量按钮都带原因 title；选中 ⇒ 清除', () => {
  assert.match(src, /var why = '先勾选文件（可用表头复选框全选已加载项）';/);
  assert.match(src, /if \(n === 0\) \{ b\.title = why; \} else \{ b\.removeAttribute\('title'\); \}/);
  assert.match(src, /'v2-batch-delete', 'v2-batch-rename', 'v2-batch-archive'/);
});

test('文案在词典里（i18n 门禁）', () => {
  assert.ok(dict.includes('"先勾选文件（可用表头复选框全选已加载项）":'));
});
