// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./audit-console.js');

test('buildQuery：空过滤返回空串、值做转义', () => {
  assert.strictEqual(m.buildQuery({}), '');
  assert.strictEqual(m.buildQuery({ action: '  ' }), '');
  assert.strictEqual(m.buildQuery({ action: 'ai.', actor: 'demo' }), 'action=ai.&actor=demo');
  assert.strictEqual(m.buildQuery({ volume: 'a b&c' }), 'volume=a%20b%26c');
});

test('buildQuery：导出时间键为 after_ts', () => {
  assert.strictEqual(m.buildQuery({ since: '2026-01-02T03:04:05Z' }, 'after_ts'),
    'after_ts=2026-01-02T03%3A04%3A05Z');
});

test('normalizeEvents：过滤坏条目、坏载荷返回空数组', () => {
  assert.deepStrictEqual(m.normalizeEvents(null), []);
  assert.deepStrictEqual(m.normalizeEvents({ events: 'x' }), []);
  const out = m.normalizeEvents({ events: [{ ts: 't1', action: 'a' }, { action: 'b' }, null] });
  assert.strictEqual(out.length, 1);
  assert.strictEqual(out[0].action, 'a');
});

// ---- 审计结果的展示口径（2026-12-04）----
//
// 缺陷：`console.js` 的汇总表把失败判成 `'failed'`，而服务端 `pkg/audit` 的失败值是
// **`error`** ⇒ 真正的失败被渲染成中性灰（看起来像没发生），且文案是英文。

test('resultLabel：协议枚举翻中文，未知取值原样', () => {
  assert.strictEqual(m.resultLabel('success'), '成功');
  assert.strictEqual(m.resultLabel('denied'), '已拒绝');
  assert.strictEqual(m.resultLabel('error'), '失败');
  assert.strictEqual(m.resultLabel('pending'), '进行中');
  assert.strictEqual(m.resultLabel(''), '—');
  assert.strictEqual(m.resultLabel('weird'), 'weird');
});

test('resultClass：error 必须是红色（pill-bad），不得落进中性色', () => {
  assert.strictEqual(m.resultClass('success'), 'pill-ok');
  assert.strictEqual(m.resultClass('denied'), 'pill-warn');
  assert.strictEqual(m.resultClass('error'), 'pill-bad');
  assert.strictEqual(m.resultClass('pending'), 'pill-mute');
  // 未知结果按失败处理（fail-loud：不要让异常结果看起来「没事」）。
  assert.strictEqual(m.resultClass('zzz'), 'pill-bad');
});

test('所有中文词条必须登记进 i18n 词典', () => {
  const i18nSrc = require('node:fs').readFileSync(require('node:path').join(__dirname, 'i18n.js'), 'utf8');
  for (const zh of ['成功', '已拒绝', '失败', '进行中']) {
    assert.ok(i18nSrc.includes('"' + zh + '"'), '词条缺失: ' + zh);
  }
});

test('uploadSummaryText：总文件数/收敛数/首次即收敛/待收敛', () => {
  const text = m.uploadSummaryText({ total_files: 3, converged_files: 2, first_pass_converged_files: 1, pending_files: 1 });
  assert.match(text, /共 3 个文件/);
  assert.match(text, /已收敛 2/);
  assert.match(text, /首次上传即收敛 1/);
  assert.match(text, /待收敛 1/);
  assert.strictEqual(m.uploadSummaryText(null), '');
  assert.strictEqual(m.uploadSummaryText({}), '');
});
