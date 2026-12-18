// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// files-actions.test.js —— 文件写操作模块里**不依赖 DOM** 的纯函数行为。
//
// 该模块整体是 DOM 视图（`(function(){ if (typeof document==='undefined'){...return;} ... })()`），
// node 下在 document 守卫处 early-return 并导出这些纯函数，故可直接 require。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./files-actions.js');

test('isSoftUnsupportedMessage：只认「外部卷无回收站」拒绝（服务端稳定前缀）', () => {
  assert.strictEqual(m.isSoftUnsupportedMessage('外部卷暂不支持回收站删除'), true);
  assert.strictEqual(m.isSoftUnsupportedMessage('删除失败：外部卷暂不支持回收站删除（卷 cloud）'), true);
  assert.strictEqual(m.isSoftUnsupportedMessage('回环地址不允许'), false);
  assert.strictEqual(m.isSoftUnsupportedMessage(''), false);
  assert.strictEqual(m.isSoftUnsupportedMessage(null), false);
  assert.strictEqual(m.isSoftUnsupportedMessage(undefined), false);
});

test('fmtSpeed：无耗时 ⇒ —（不编造 0 B/s）', () => {
  assert.strictEqual(m.fmtSpeed(1024, 0), '—');
  assert.strictEqual(m.fmtSpeed(1024, null), '—');
  assert.strictEqual(m.fmtSpeed(1024, undefined), '—');
});

test('fmtSpeed：B/s → KB/s → MB/s 三段与小数位', () => {
  assert.strictEqual(m.fmtSpeed(500, 1000), '500 B/s');       // < 1 KiB/s
  assert.strictEqual(m.fmtSpeed(2048, 1000), '2 KB/s');       // ≥ 1 KiB/s（无小数）
  assert.strictEqual(m.fmtSpeed(2621440, 1000), '2.5 MB/s');  // ≥ 1 MiB/s（保留 1 位）
  assert.strictEqual(m.fmtSpeed(1048576, 1000), '1.0 MB/s');  // 恰为 1 MiB/s 边界
});
