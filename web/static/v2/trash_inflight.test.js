// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// trash_inflight.test.js：回收站行内写按钮（恢复/彻底删除）必须防连点。
//
// 缺陷（2026-12-07，人工使用体验）：点到列表刷新之间没有反馈 ⇒ 慢网络连点，
// 第二次必然失败并弹出「恢复失败」（第一次其实成功了 ⇒ 假失败）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'trash.js'), 'utf8');

test('恢复 / 彻底删除 两个行内按钮都接 inflightGuard', () => {
  assert.match(src, /inflightGuard\(btn, function \(\) \{ return restore\(e\); \}\)/);
  assert.match(src, /inflightGuard\(del, function \(\) \{ return purge\(e\); \}\)/);
});

test('被保护的 action 必须返回 Promise（否则 guard 不会禁用按钮）', () => {
  assert.match(src, /return api\.json\('POST', '\/api\/trash\/restore' \+ q, \{\}\)/);
  assert.match(src, /return api\.json\('DELETE', '\/api\/trash' \+ q\)/);
  assert.match(src, /if \(skip\) \{ return go\(\); \}/, '跳过确认分支也要把 Promise 交回');
});
