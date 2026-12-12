// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// files_pane_feedback.test.js：文件页的状态变更必须**播报**，且编辑面按「改动」启用。
//
// 缺陷（2026-12-12 真实浏览器实测）：
//  1. 表头按 Enter 排序 ⇒ 列表顺序变了、`aria-sort` 变了，**没有任何播报**（读屏用户听不到反应）；
//  2. 打开文件详情抽屉 ⇒ 焦点移到关闭按钮，但没有一句「打开了哪个文件」；
//  3. 抽屉页签按 ←/→ 切换 ⇒ 同样静默；
//  4. Meta 编辑器**恒可保存**：对没有 extra 的文件（编辑器初始为空）点保存得到
//     「extra 不能为空」—— 用户什么都没改，却被当成「把内容清空了」。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const view = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const insp = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

test('排序必须播报当前排序列与方向（整句模板 + 列名先翻译）', () => {
  const i = view.indexOf('function applySort(');
  const body = view.slice(i, view.indexOf('\n  }', i));
  assert.match(body, /已按\{\{col\}\}(降序|升序)排序/, '必须用整句模板播报');
  assert.match(body, /dom\.announce\(/, '必须调用 v2dom.announce');
  assert.match(body, /col = I\.tp\(col\)/, '列名要先按当前语言翻译，否则英文模式留下中文列名');
  assert.match(dict, /"已按\{\{col\}\}升序排序"/, '词典缺升序播报词条');
  assert.match(dict, /"已按\{\{col\}\}降序排序"/, '词典缺降序播报词条');
});

test('排序表头保持 columnheader 语义（aria-sort 只对 columnheader 有效）', () => {
  // 关键：HTML 不得再给 th 写 role="button" —— 那会让 aria-sort 被 AT 忽略，
  // 「当前升序/降序」这条信息就丢了（键盘可达性由 tabindex+Enter 保证，不依赖 role=button）。
  assert.ok(!/class="(r )?sortable" data-sort="(name|size|time)" role="button"/.test(html),
    'th.sortable 不得带 role="button"');
  assert.match(html, /class="sortable" data-sort="name" tabindex="0"/, '仍须 tabindex=0 可聚焦');
});

test('打开抽屉与切换页签都要播报', () => {
  const openIdx = insp.indexOf('function open(name)');
  const openBody = insp.slice(openIdx, insp.indexOf('\n  }', openIdx));
  assert.match(openBody, /文件详情已打开：\{\{name\}\}/, '打开抽屉必须播报文件名');
  const tabIdx = insp.indexOf('function showTab(');
  const tabBody = insp.slice(tabIdx, insp.indexOf('\n  }', tabIdx));
  assert.match(tabBody, /已切换到 \{\{tab\}\}/, '页签切换必须播报');
  assert.match(tabBody, /if \(!quiet\)/, '打开抽屉时不得再重复播一次页签名');
  assert.match(insp, /showTab\('info', false, true\)/, 'open() 必须静默定位到概览页签');
  assert.match(dict, /"文件详情已打开：\{\{name\}\}"/);
  assert.match(dict, /"已切换到 \{\{tab\}\}"/);
});

test('Meta 保存按「有没有改动」启用（禁用态自解释）', () => {
  assert.match(insp, /function syncMetaSave\(\)/, '必须有 syncMetaSave');
  const i = insp.indexOf('function syncMetaSave(');
  const body = insp.slice(i, insp.indexOf('\n  }', i));
  assert.match(body, /save\.disabled = !dirty/, '未改动 ⇒ 禁用');
  assert.match(body, /没有需要保存的修改/, '禁用时必须说明原因');
  // 所有「基线变化」的时机都要同步：打开/回填/保存成功/关闭/输入
  const calls = insp.match(/syncMetaSave\(\)/g) || [];
  assert.ok(calls.length >= 5, `syncMetaSave 调用点太少（${calls.length}），基线变化处必须同步`);
  assert.match(dict, /"没有需要保存的修改"/);
});
