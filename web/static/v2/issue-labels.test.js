// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 事项枚举的中文展示（纯函数，零依赖）。
//
// 缺陷（2026-12-04 审计）：控制台事项表的 `kind`/`status` 直接显示协议枚举
// （`blob_chunk_missing`、`needs_human`），把内部词汇给了用户。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const L = require('./issue-labels.js');

test('kind: 协议枚举翻中文；未知取值原样返回；空值 —', () => {
  assert.strictEqual(L.kind('blob_chunk_missing'), '文件分块缺失');
  assert.strictEqual(L.kind('cloud_download_failed'), '云端下载失败');
  assert.strictEqual(L.kind('other'), '其他');
  assert.strictEqual(L.kind(''), '—');
  assert.strictEqual(L.kind(undefined), '—');
  // 未登记 ⇒ 原样（不吞成「其他」，否则新 Kind 永远看不见且门禁无从发现）。
  assert.strictEqual(L.kind('brand_new_kind'), 'brand_new_kind');
});

test('status: 四态 + ignored 都有中文', () => {
  assert.strictEqual(L.status('open'), '待处理');
  assert.strictEqual(L.status('retrying'), '重试中');
  assert.strictEqual(L.status('resolved'), '已解决');
  assert.strictEqual(L.status('needs_human'), '需人工处理');
  assert.strictEqual(L.status('ignored'), '已忽略');
  assert.strictEqual(L.status(''), '—');
  assert.strictEqual(L.status('weird'), 'weird');
});

test('所有中文词条必须登记进 i18n 词典（v2 整串查表）', () => {
  const i18nSrc = require('node:fs').readFileSync(require('node:path').join(__dirname, 'i18n.js'), 'utf8');
  const zh = new Set([
    ...Object.values(L.KIND_LABELS),
    ...Object.values(L.STATUS_LABELS)
  ]);
  for (const s of zh) {
    assert.ok(i18nSrc.includes('"' + s + '"'), '词条缺失: ' + s);
  }
});
