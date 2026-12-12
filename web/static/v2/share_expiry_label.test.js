// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// share_expiry_label.test.js：分享「无过期时间」必须显式说「永久」。
//
// 缺陷（2026-12-07，人工使用体验）：分享行是「有效期 <expires_at 或 —>」——
// 永久有效时显示「—」，与「信息缺失/未知」无法区分。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('无过期时间 ⇒ 「永久」（不再回落到 —）', () => {
  assert.match(src, /var exp = s\.expire_at \|\| s\.expires_at;/);
  // 有值时必须**本地化**（服务端给 RFC3339，直接显示是 `2026-12-19T21:28:55+08:00`）；
  // 无值时才回落「永久」。两种情形都不能出现 `—`。
  assert.match(src, /var expText = '永久';/);
  assert.match(src, /expText = \(fmt && !isNaN\(expMs\)\) \? fmt\.formatTime\(expMs\) : String\(exp\);/);
  assert.match(src, /'有效期 ' \+ \(expText \|\| '永久'\)/);
  assert.ok(!/有效期 ' \+ \(s\.expire_at \|\| s\.expires_at \|\| '—'\)/.test(src), '旧的 — 回落必须删除');
});

test('「永久」必须进词典（i18n 覆盖门禁）', () => {
  assert.match(dict, /"永久": "Permanent"/);
});
