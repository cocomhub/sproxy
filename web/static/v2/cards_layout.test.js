// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cards_layout.test.js：窄屏卡片化必须**多列排布**，且名称/操作跨整行；长文本可断行。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：≤760px 卡片模式原先每格独占一行 ——
// 一张 6 列的文件卡片高达 **190px**，一屏只能看 3 个文件；长文件名（96 字符）把行撑得更高。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
const files = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const cloud = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');
const trash = fs.readFileSync(path.join(__dirname, 'trash.js'), 'utf8');

test('卡片内部按多列排布（auto-fit），不再一格一行', () => {
  const m = css.match(/@media \(max-width: 760px\) \{[\s\S]*?\n\}/);
  assert.ok(m, '缺少窄屏卡片化规则');
  assert.match(m[0], /grid-template-columns: repeat\(auto-fit, minmax\(120px, 1fr\)\)/,
    '短字段（卷/大小/时间）必须并排，否则一张卡片 190px 高');
});

test('名称与操作跨整行（按类名而不是列序号，三张表列数不同）', () => {
  const m = css.match(/@media \(max-width: 760px\) \{[\s\S]*?\n\}/);
  assert.match(m[0], /\.table\.cards-narrow td\.name \{ grid-column: 1 \/ -1; \}/);
  assert.match(m[0], /\.table\.cards-narrow td\.actions \{ grid-column: 1 \/ -1[^}]*\}/);
});

test('三张表都标记名称单元格为 .name', () => {
  assert.match(files, /nameTd\.className = 'clip name'/);
  assert.match(cloud, /nameTd\.className = 'clip mono name'/);
  // 回收站名称同时带 `clip`（长 rel 路径必须能断行，见 longtext_wrap.test.js）。
  assert.match(trash, /name\.className = 'mono name clip'/);
});

test('长文本可断行（文件名/任务名不会把卡片撑出屏幕）', () => {
  assert.match(css, /\.table\.cards-narrow td\.clip \{ overflow-wrap: anywhere; \}/);
});

test('文件名与抽屉标题都有 title（长名可看全）', () => {
  assert.match(files, /link\.title = file\.name;/, '文件名悬停要能看全名');
  const insp = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');
  assert.match(insp, /titleEl\.title = name;/, '抽屉标题超长时被 ellipsis，必须有 title');
  assert.match(cloud, /nameTd\.title = \(t\.filename && t\.url\)/, '任务名也要能看全（名字/URL）');
});
