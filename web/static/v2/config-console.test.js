// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./config-console.js');

test('diffConfig：只保留变化的可写字段', () => {
  const orig = { log_level: 'info', max_upload_bytes: 100, web_tunnel: false, addr: ':1' };
  assert.deepStrictEqual(m.diffConfig(orig, { log_level: 'info', max_upload_bytes: 100, web_tunnel: false }), {});
  assert.deepStrictEqual(m.diffConfig(orig, { log_level: 'debug', max_upload_bytes: 200, web_tunnel: true }),
    { log_level: 'debug', max_upload_bytes: 200, web_tunnel: true });
  assert.deepStrictEqual(m.diffConfig(orig, { addr: ':2' }), {});
});

test('diffConfig：缺省原值视为变化', () => {
  assert.deepStrictEqual(m.diffConfig(null, { log_format: 'json' }), { log_format: 'json' });
});

test('parseBytes：仅接受非负整数字节串', () => {
  assert.strictEqual(m.parseBytes('1048576'), 1048576);
  assert.strictEqual(m.parseBytes(' 0 '), 0);
  assert.strictEqual(m.parseBytes(''), null);
  assert.strictEqual(m.parseBytes('-1'), null);
  assert.strictEqual(m.parseBytes('1GiB'), null);
  assert.strictEqual(m.parseBytes('1.5'), null);
});

test('configPrefillAllowed：有未保存改动时不得用服务端值覆盖表单', () => {
  // 正常：没改过 ⇒ 允许刷新（进入分区时的首次填充）。
  assert.strictEqual(m.configPrefillAllowed(false, false), true);
  // 核心回归：改过 ⇒ 自动刷新必须让路（否则切走再切回就把用户输入冲掉）。
  assert.strictEqual(m.configPrefillAllowed(true, false), false);
  // 显式「重新载入」/保存成功后 ⇒ force 允许覆盖（用户自己要求丢弃改动）。
  assert.strictEqual(m.configPrefillAllowed(true, true), true);
});
