// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// share_max_validation.test.js：「下载上限」输入必须显式校验（0 = 不限，非法必须报错）。
//
// 缺陷（2026-12-07，人工使用体验）：`Number(raw) || 0` ⇒ 填 `abc` / `-1` / `1e3` 都变成
// **0 = 不限下载次数**（用户以为限了 N 次，实际无限，分享发出去后无法收回）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');

test('解析规则：空/0 ⇒ 不限；非负整数 ⇒ 原值；其它 ⇒ 报错', () => {
  // 纯函数在 IIFE 内，这里按源码断言规则（运行时由 e2e 覆盖）。
  assert.match(src, /function parseShareMax\(raw\)/);
  assert.match(src, /if \(!s\) \{ return \{ ok: true, value: 0, error: '' \}; \}/);
  assert.match(src, /if \(!\/\^\[0-9\]\+\$\/\.test\(s\)\) \{/);
  assert.match(src, /下载上限只能是整数（0 表示不限次数）/);
});

test('createShare 必须用解析结果，且非法时**不**发起请求', () => {
  assert.match(src, /var maxParsed = parseShareMax\(\(el\('v2-share-max'\) \|\| \{\}\)\.value\);/);
  assert.match(src, /if \(!maxParsed\.ok\) \{[\s\S]{0,200}return Promise\.resolve\(\);/);
  assert.ok(!/var maxDl = Number\(el\('v2-share-max'\)\.value\) \|\| 0;/.test(src), '旧的静默归零必须删除');
});

test('导出给单测/e2e 使用', () => {
  assert.match(src, /window\.v2inspector = \{ open: open, close: close, parseShareMax: parseShareMax \};/);
});
