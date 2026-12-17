// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// longtext_wrap.test.js：长文本必须「适配容器宽度」而不是把表格/面板撑出横向滚动。
//
// 缺陷背景（2026-12-11 真实浏览器实测）：
//   · 事项表：云下载失败事项的路径是**整条 URL**（实测 204 字符无空格）⇒ 表格被撑到 2038px
//     （容器 1082），整个控制台出现横向滚动条；同时动作列被推远，路径列反被压到 223px，
//     一行事项高达 312px（160 字符说明 + 长 URL）。
//   · `.table td.clip`（`overflow-wrap:anywhere`）这条样式**早就存在但没有任何视图用**（死样式）。
//   · 预览标题：127 字符文件名在 1400px 下仍被裁掉 158px，且没有 `title` ⇒ 全名无处可看。
//   · 窄屏卡片化时勾选框格子只有 15px，24×24 命中区溢出到相邻格。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const css = read('components.css');
const consoleSrc = read('console.js');
const trash = read('trash.js');
const cloudTable = read('cloud-table.js');
const filesView = read('files-view.js');
const preview = read('preview.js');
const filesActions = read('files-actions.js');
const html = read('index.html');

test('`.table td.clip` 不再是死样式：四张表的「用户长文本」单元格都用它', () => {
  assert.match(css, /\.table td\.clip \{ overflow-wrap: anywhere; word-break: break-word; \}/);
  assert.match(css, /\.table td\.clip > \* \{ max-width: 100%; \}/);
  assert.match(filesView, /nameTd\.className = 'clip name';/, '文件表名称');
  assert.match(cloudTable, /nameTd\.className = 'clip mono name';/, '任务表名称');
  assert.match(trash, /name\.className = 'mono name clip';/, '回收站名称');
  assert.match(consoleSrc, /path\.className = 'ipath clip';/, '事项表路径（整条 URL）');
});

test('事项表：动作列收缩到内容宽，路径列拿剩余空间（否则路径被压到 223px、行高 312px）', () => {
  const seg = html.slice(html.indexOf('id="v2-cs-issues"') - 900, html.indexOf('id="v2-cs-issues"'));
  assert.match(seg, /<th class="w-shrink" scope="col"><\/th>/, '动作列必须 .w-shrink（= width:1%，nowrap 收缩到内容宽）');
  assert.ok(!/<th class="w-\d+" scope="col"><\/th>/.test(seg), '动作列不得再写死固定宽度（实际要 ~310px）');
});

test('事项说明最多 3 行，完整内容走 title（不再把行撑到 300px+）', () => {
  assert.match(css, /\.ipath-detail \{[^}]*-webkit-line-clamp: 3;/);
  assert.match(consoleSrc, /p2\.className = 'muted ipath-detail'/);
  assert.match(consoleSrc, /if \(it\.detail\) \{ p2\.title = it\.detail;/, '说明必须有 title 才能看全文');
});

test('预览标题换行显示（不省略）并带 title', () => {
  // 允许换行 = 适配宽度；不能再是 nowrap + ellipsis（127 字符名在 1400px 下仍被裁）。
  const rule = css.slice(css.indexOf('.preview header b'), css.indexOf('.preview header b') + 260);
  assert.ok(!/white-space: nowrap/.test(rule), '预览标题不得 nowrap');
  assert.match(rule, /overflow-wrap: anywhere/);
  assert.match(preview, /function setTitle\(name\)/);
  assert.match(preview, /t\.title = name;/);
  // 两处打开路径都要走 setTitle（文件预览 / 云端任务预览）。
  assert.strictEqual((preview.match(/setTitle\(name\);/g) || []).length, 2);
});

test('上传行的长文件名可悬停看全名（单行省略号不丢信息）', () => {
  assert.match(filesActions, /name\.title = file\.name;/);
});

test('窄屏卡片化：勾选框格子至少容得下 24×24 命中区', () => {
  assert.match(css, /\.table\.cards-narrow td:nth-child\(1\):has\(\.cb\) \{ justify-self: start; min-width: 24px; \}/);
});

test('预览头部为浮动关闭按钮留位（否则长文件名时头部「关闭」被压在浮动 ✕ 下面点不到）', () => {
  const rule = css.slice(css.indexOf('.preview header {'), css.indexOf('.preview header {') + 420);
  assert.match(rule, /padding: 10px 58px 10px 16px;/, '右侧必须留出 #v2-pv-float-close（34px + 14px 边距）');
  // 标题不能 grow（grow 会把头部按钮推到最右，与浮动关闭重叠）。
  const titleRule = css.slice(css.indexOf('.preview header b'), css.indexOf('.preview header b') + 260);
  assert.match(titleRule, /flex: 0 1 auto/);
});
