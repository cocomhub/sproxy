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
  // 列名也必须走 tp（尊重当前语言）：`text()` 是 zh→en 查表、**不看当前语言** ⇒
  // 中文模式会拼出「按Size升序排序」（2026-12-10 真实浏览器实测）。
  assert.match(src, /var colText = \(I && I\.tp\) \? I\.tp\(col\) :/);
  assert.match(src, /I\.tp\(tpl, \{ col: colText \}\)/);
  // 首屏就要有动态 label（否则读屏首帧拿到 HTML 静态文案）。
  assert.ok(src.includes('renderSortMarks();'), 'init 里必须首屏渲染');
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
