// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// drawer_dirty.test.js：卷详情抽屉「未保存的规则修改」必须拦一下（不能静默丢弃）。
//
// 缺陷（2026-12-07，人工使用体验）：规则编辑是内存态，用户敲完规则按 Esc / 点遮罩，
// 抽屉直接关闭、修改丢失，且没有任何提示。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'volume-drawer.js'), 'utf8');

test('关闭抽屉时若有未保存修改 ⇒ 危险确认（默认焦点在取消）', () => {
  assert.match(src, /if \(!force && state\.dirty && window\.v2confirm\) \{/, '必须先检查 dirty');
  assert.match(src, /title: '放弃未保存的修改？'/, '确认文案要说明会丢失修改');
  assert.match(src, /okText: '放弃修改', danger: true/, '必须是危险确认（danger 会默认聚焦取消）');
  assert.match(src, /state\.dirty = false;\n        return closeDrawer\(true\);/, '确认后才真正关闭');
});

test('所有编辑点都要标脏；保存成功与打开时清零', () => {
  const marks = src.split('markDirty()').length - 1;
  assert.ok(marks >= 6, '规则四列 + 模式 + 增删都要标脏（实际 ' + marks + ' 处 markDirty）');
  assert.match(src, /state\.dirty = false;   \/\/ 重新打开/, '打开时清零');
  assert.match(src, /state\.dirty = false;\n        if \(window\.v2toast\) \{ window\.v2toast\('ok', '分块规则已保存'\)/, '保存成功清零');
});

test('规则表有稳定 id（e2e/排障可定位）', () => {
  assert.match(src, /tbody\.id = 'v2-vd-rule-body';/, '规则表 tbody 必须有稳定 id');
});
