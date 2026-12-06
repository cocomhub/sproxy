// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 节点质量分档的**展示口径**（纯函数，零依赖）。
//
// 缺陷（2026-12-04 审计）：`/api/hub/nodes` 的 `quality` 是机器值（healthy/degraded/stale），
// 控制台把它**原样**显示在中文界面里；且后端在「没有 mux（无观测面）」时返回 healthy，
// 等于「没看见任何信号」也报健康。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const mc = require('./mesh-console.js');

test('qualityLabel: 机器值翻成中文状态词', () => {
  assert.strictEqual(mc.qualityLabel('healthy'), '健康');
  assert.strictEqual(mc.qualityLabel('degraded'), '降级');
  assert.strictEqual(mc.qualityLabel('stale'), '陈旧');
  assert.strictEqual(mc.qualityLabel('unknown'), '未知');
});

test('qualityLabel: 空值给 —，未知取值原样返回（不猜不吞）', () => {
  assert.strictEqual(mc.qualityLabel(''), '—');
  assert.strictEqual(mc.qualityLabel(undefined), '—');
  assert.strictEqual(mc.qualityLabel('weird'), 'weird');
});

test('qualityLabel: 中文词条必须在词典里（v2 整串查表）', () => {
  const i18nSrc = require('node:fs').readFileSync(require('node:path').join(__dirname, 'i18n.js'), 'utf8');
  for (const zh of ['健康', '降级', '陈旧', '未知']) {
    assert.ok(i18nSrc.includes('"' + zh + '"') || i18nSrc.includes("'" + zh + "'"),
      '词条缺失: ' + zh);
  }
});
