// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 通知历史分区的「结果是否完整」判据（纯函数，零依赖）。
//
// 缺陷（2026-12-04 审计）：`GET /api/notify/history?limit=N` 静默截断——历史是有界 ring
// （最近 200 条），`limit` 只截取本页，但响应既不标 `truncated` 也不给 `total` ⇒ UI 把
// 「只给了最近 N 条」显示成「这就是全部」（读面撒谎）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const nc = require('./notify-console.js');

test('historyNotice: truncated=true 才给提示', () => {
  assert.strictEqual(nc.historyNotice({ truncated: true }), '仅显示最近一批通知记录（更早的未显示）');
  assert.strictEqual(nc.historyNotice({ truncated: false }), '');
  assert.strictEqual(nc.historyNotice({}), '');
  assert.strictEqual(nc.historyNotice(null), '');
  // 非布尔 true（如字符串 "true"）不算：判定不绑弱类型。
  assert.strictEqual(nc.historyNotice({ truncated: 'true' }), '');
});

test('historyNotice: 文案必须整句命中词典（v2 i18n 不做拼接）', () => {
  const i18nSrc = require('node:fs').readFileSync(require('node:path').join(__dirname, 'i18n.js'), 'utf8');
  const notice = nc.historyNotice({ truncated: true });
  assert.ok(i18nSrc.includes('"' + notice + '"'), '提示文案必须登记进 i18n 词典: ' + notice);
});
