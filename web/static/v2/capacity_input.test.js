// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// capacity_input.test.js：建卷「容量」输入必须显式校验。
//
// 缺陷（2026-12-07，人工使用体验）：此前 `Number(raw) || 0` —— 用户填 `1G` / `-5` / `12.5` 都会
// 静默变成 **0 = 不限**（配额本意反转成无限），用户还以为限住了。

const assert = require('node:assert/strict');
const path = require('node:path');
const test = require('node:test');

const m = require(path.join(__dirname, 'volumes-console.js'));

test('空串 / 0 ⇒ 不限（合法）', () => {
  assert.deepEqual(m.parseCapacityInput(''), { ok: true, value: 0, error: '' });
  assert.deepEqual(m.parseCapacityInput('   '), { ok: true, value: 0, error: '' });
  assert.deepEqual(m.parseCapacityInput('0'), { ok: true, value: 0, error: '' });
});

test('非负整数 ⇒ 原值', () => {
  assert.equal(m.parseCapacityInput('1048576').value, 1048576);
  assert.equal(m.parseCapacityInput(' 2048 ').value, 2048);
});

test('单位 / 小数 / 负数 / 非数字 ⇒ 报错（不再静默变 0=不限）', () => {
  for (const bad of ['1G', '1GiB', '12.5', '-5', 'abc', '1 000', '1e9', '0x10']) {
    const r = m.parseCapacityInput(bad);
    assert.equal(r.ok, false, `${bad} 必须被判非法`);
    assert.ok(r.error.length > 0, `${bad} 必须给出原因`);
  }
});

test('超出安全整数范围 ⇒ 报错', () => {
  const r = m.parseCapacityInput('9007199254740993');
  assert.equal(r.ok, false);
});
