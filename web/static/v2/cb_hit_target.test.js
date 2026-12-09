// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cb_hit_target.test.js：复选框的**可点区域**必须 ≥24×24（WCAG 2.5.8 AA）。
//
// 缺陷（2026-12-10 真实浏览器实测）：表格里的裸 15px 复选框（全选 / 每行选择）命中区只有 15×15，
// 鼠标在密集表格里很难点中、触屏几乎点不到。修法是**视觉尺寸不变、命中区变大**：
// 用 `label.cb-hit` 撑出 24×24（负 margin 抵掉多出来的空间，不改变行高/列宽）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
const filesView = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const cloudTable = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

test('.cb-hit 的命中区是 24×24，且视觉尺寸不受影响', () => {
  const m = css.match(/\.cb-hit \{[^}]*\}/);
  assert.ok(m, '缺少 .cb-hit 规则');
  assert.match(m[0], /width: 24px/, '命中区宽度必须 24px');
  assert.match(m[0], /height: 24px/, '命中区高度必须 24px');
  // 视觉尺寸仍是 15px（密度不变）。
  assert.match(css, /\.cb \{[^}]*width: 15px[^}]*height: 15px/, '复选框视觉尺寸应保持 15px');
});

test('文件页行内复选框包在 label.cb-hit 里', () => {
  assert.match(filesView, /hit\.className = 'cb-hit'/, 'files-view 必须用 label.cb-hit 包裹');
  assert.match(filesView, /hit\.appendChild\(cb\)/);
});

test('任务表行内复选框包在 label.cb-hit 里', () => {
  assert.match(cloudTable, /hit\.className = 'cb-hit'/, 'cloud-table 必须用 label.cb-hit 包裹');
});

test('表头「全选」也包在 label.cb-hit 里', () => {
  assert.match(html, /<label class="cb-hit"><input class="cb" id="v2-select-all"/);
});
