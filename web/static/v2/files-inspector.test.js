// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// files-inspector.test.js —— 文件检查器里**不依赖 DOM** 的纯函数（回填判据的降级路径）。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./files-inspector.js');

// 回归锁定：`v2dirty`（唯一实现）未装配时，判据必须退化为「只判空」的保守实现 ——
// 不会因为拿不到 dirty 状态就把已有值覆盖掉（宁可少回填，不可覆盖用户输入）。
test('prefillAllowed：v2dirty 未装配 ⇒ 只判空（有值不回填、空值可回填）', () => {
  assert.strictEqual(m.prefillAllowed(false, { value: 'x' }), false); // 已有值 ⇒ 不回填
  assert.strictEqual(m.prefillAllowed(false, { value: '' }), true);   // 空 ⇒ 可回填
  assert.strictEqual(m.prefillAllowed(false, null), true);            // 无 opts ⇒ 视为空
  assert.strictEqual(m.prefillAllowed(false, {}), true);              // 无 value ⇒ 视为空
});

test('prefillAllowed：降级路径忽略 isDirty（只判空，不依赖编辑态）', () => {
  assert.strictEqual(m.prefillAllowed(true, { value: 'x' }), false);
  assert.strictEqual(m.prefillAllowed(true, { value: '' }), true);
});
