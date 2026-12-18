// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// cloud-table.test.js —— 云端任务表格渲染层里**不依赖 DOM** 的纯函数。
//
// 注意：`statusClass` 与 transfer.js 的同名函数是**同口径**（两页复用同一状态语义）；
// 各自锁定，避免任一处单独漂移。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./cloud-table.js');

test('statusClass：完成/失败/取消 三态固定，其余一律 pill-info', () => {
  assert.strictEqual(m.statusClass('completed'), 'pill-ok');
  assert.strictEqual(m.statusClass('failed'), 'pill-bad');
  assert.strictEqual(m.statusClass('cancelled'), 'pill-mute');
  assert.strictEqual(m.statusClass('running'), 'pill-info');
  assert.strictEqual(m.statusClass(''), 'pill-info');
  assert.strictEqual(m.statusClass(undefined), 'pill-info');
});

test('destructiveHint：仅覆盖写入有文案，其余空串', () => {
  assert.strictEqual(
    m.destructiveHint('retry_transfer_overwrite'),
    '将覆盖目标位置已存在的文件（无备份、不可撤销）'
  );
  assert.strictEqual(m.destructiveHint('cancel'), '');
  assert.strictEqual(m.destructiveHint(undefined), '');
});
