// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./keyboard.js');

test('filterCommands：空查询返回全部、按标签/关键字匹配、无匹配返回空', () => {
  // 分区命令**从 DOM 生成**（Node 下没有 DOM ⇒ 只有固定的导航/动作项）。
  // 分区项的标签/域名由 e2e `TestV2_CommandPaletteSectionsFollowDomains` 在真实浏览器里锁。
  const items = m.commandItems();
  assert.ok(items.length >= 8, '至少要有导航 + 动作命令');
  assert.strictEqual(m.filterCommands(items, '').length, items.length);
  const legacy = m.filterCommands(items, '旧版');
  assert.ok(legacy.length >= 1 && legacy[0].id === 'act-legacy');
  assert.deepStrictEqual(m.filterCommands(items, '不存在的命令'), []);
  // 不得再把分区写死在 JS 里（漂移源：全部标「控制台 · X」+ 留着已迁走的云端任务）。
  assert.ok(!items.some((x) => x.id.indexOf('cs-') === 0), '分区命令必须来自 DOM，不能手写');
});

test('nextIndex：循环前进/后退、空列表为 0', () => {
  assert.strictEqual(m.nextIndex(0, 3, 1), 1);
  assert.strictEqual(m.nextIndex(2, 3, 1), 0);
  assert.strictEqual(m.nextIndex(0, 3, -1), 2);
  assert.strictEqual(m.nextIndex(0, 0, 1), 0);
});

test('clampIndex：越界收敛到边界', () => {
  assert.strictEqual(m.clampIndex(-3, 4), 0);
  assert.strictEqual(m.clampIndex(9, 4), 3);
  assert.strictEqual(m.clampIndex(0, 0), 0);
});
