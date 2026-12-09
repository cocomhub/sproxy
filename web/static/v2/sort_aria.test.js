// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// sort_aria.test.js：可排序表头的 aria-label 必须动态（「按下会怎样」）+ 走 i18n 整句模板。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('三档整句模板（不拼接变量）', () => {
  assert.match(src, /tpl = '按\{\{col\}\}升序排序';/);
  assert.match(src, /tpl = '\{\{col\}\}当前降序，按下改为升序';/);
  assert.match(src, /tpl = '\{\{col\}\}当前升序，按下改为降序';/);
  // 拼接写法必须不存在（会在英文模式留下中文碎片，i18n 属性门禁会抓）。
  assert.ok(!src.includes("'按' + col + '升序排序'"), '不得用字符串拼接构造 aria-label');
});

test('走 i18n.tp（命名占位符，翻译后再回填）', () => {
  // 列名是中文词条（不在 DICT 的短 key 表里）⇒ 必须走 text()(lookup/ZH2EN) 而不是 t()。
  assert.match(src, /var colText = \(I && I\.text\) \? \(I\.text\(col\) \|\| col\) : col;/);
  assert.match(src, /I\.tp\(tpl, \{ col: colText \}\)/);
});

test('语言切换后重算 label（动态文案不走 applyAttrs）', () => {
  assert.match(src, /window\.addEventListener\('v2:lang', renderSortMarks\)/);
});

test('aria-sort 仍按 active/order 设置（状态与动作分开表达）', () => {
  assert.match(src, /th\.setAttribute\('aria-sort', active \? \(desc \? 'descending' : 'ascending'\) : 'none'\);/);
});

test('三条整句模板在词典里（i18n 门禁）', () => {
  for (const k of ['按{{col}}升序排序', '{{col}}当前降序，按下改为升序', '{{col}}当前升序，按下改为降序']) {
    assert.ok(dict.includes(`"${k}":`), `缺词条：${k}`);
  }
});
