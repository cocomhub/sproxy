// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chip_aria.test.js：筛选 chip 的 aria-label 必须说明「是任务数」（数字不能光秃秃）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

// 任务表引擎已归 console.js（传输页只是宿主）⇒ 计数器实现也在那里。
const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('四个 chip 都有稳定 id，且 setChip 写整句 aria-label', () => {
  for (const id of ['v2-tf-all-chip', 'v2-tf-running-chip', 'v2-tf-failed-chip', 'v2-tf-completed-chip']) {
    assert.ok(html.includes(`id="${id}"`), `缺 chip id：${id}`);
    assert.ok(src.includes(`'${id}'`), `渲染未引用 chip id：${id}`);
  }
  assert.match(src, /var tpl = '\{\{name\}\}：\{\{n\}\} 个任务';/);
  assert.match(src, /chip\.setAttribute\('aria-label', \(I && I\.tp\) \? I\.tp\(tpl, \{ name: name, n: text \}\) : tpl\);/);
});

test('partial 时说明 `+` 的含义，完整时清掉', () => {
  assert.match(src, /if \(partial\) \{ chip\.title = '数字后带 \+ 表示只统计了已加载的任务（还有更多未加载）'; \}/);
  assert.match(src, /else \{ chip\.removeAttribute\('title'\); \}/);
});

test('两条文案在词典里（i18n 门禁）', () => {
  assert.ok(dict.includes('"{{name}}：{{n}} 个任务":'));
  assert.ok(dict.includes('"数字后带 + 表示只统计了已加载的任务（还有更多未加载）":'));
});
