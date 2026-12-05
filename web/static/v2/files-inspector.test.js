// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// files-inspector.test.js —— 锁「迟到响应不得改写用户正在编辑的 meta」。
//
// 背景（2026-12-04）：CI 上 `TestV2Shell_RouteThemeAndEntry` 偶发
//   `JSON 非法：Unexpected non-whitespace character after JSON at position 2`
// 即编辑框里出现了 `{}` 与已输入文本的拼接 —— 说明有并发的 `loadMeta` 响应写进了
// 半输入态。原判据只有 `!editor.value`（空才预填），无法区分「用户清空后正在重输」
// 与「没人动过」。修法：加 dirty（用户 input 过）判据。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./files-inspector.js');

test('metaPrefillAllowed：没动过、为空、未预填过 ⇒ 允许预填', () => {
  assert.strictEqual(m.metaPrefillAllowed(false, '', false), true);
  assert.strictEqual(m.metaPrefillAllowed(false, undefined, false), true);
});

test('metaPrefillAllowed：本次打开已预填过 ⇒ 不再改写（迟到响应一律丢弃）', () => {
  assert.strictEqual(m.metaPrefillAllowed(false, '', true), false);
  assert.strictEqual(m.metaPrefillAllowed(false, '{"a":1}', true), false);
});

test('metaPrefillAllowed：用户已改动 ⇒ 任何值都不覆盖（核心回归）', () => {
  assert.strictEqual(m.metaPrefillAllowed(true, '', false), false, '用户清空后正在重输也不许覆盖');
  assert.strictEqual(m.metaPrefillAllowed(true, '{"code":"X"}', true), false);
});

test('metaPrefillAllowed：框里已有内容 ⇒ 不覆盖', () => {
  assert.strictEqual(m.metaPrefillAllowed(false, '{}', false), false);
  assert.strictEqual(m.metaPrefillAllowed(false, ' ', false), false);
});
