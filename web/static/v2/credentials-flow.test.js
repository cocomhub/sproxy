// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// credentials-flow.test.js —— 凭据流程共享核心里**不依赖 DOM** 的纯函数。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./credentials-flow.js');

test('isLoopbackError：仅 403 + 回环/loopback 文案 才算（用于展示可执行指引）', () => {
  assert.strictEqual(m.isLoopbackError({ status: 403, message: '仅允许回环地址注册' }), true);
  assert.strictEqual(m.isLoopbackError({ status: 403, message: 'loopback only' }), true);
  assert.strictEqual(m.isLoopbackError({ status: 403, message: 'LOOPBACK' }), true); // 大小写不敏感
});

test('isLoopbackError：状态码或文案不匹配都不得误判', () => {
  assert.strictEqual(m.isLoopbackError({ status: 401, message: '回环' }), false);   // 非 403
  assert.strictEqual(m.isLoopbackError({ status: 403, message: '禁止访问' }), false); // 无回环关键词
  assert.strictEqual(m.isLoopbackError({ status: 403 }), false);                     // 无 message
  assert.strictEqual(m.isLoopbackError(null), false);
  assert.strictEqual(m.isLoopbackError(undefined), false);
});
