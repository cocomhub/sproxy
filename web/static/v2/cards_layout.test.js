// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cards_layout.test.js：窄屏卡片化必须**多列排布**，且名称/操作跨整行；长文本可断行。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：卡片模式原先每格独占一行 ——
// 一张 6 列的文件卡片高达 **190px**，一屏只能看 3 个文件；长文件名（96 字符）把行撑得更高。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
const files = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const cloud = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');
const trash = fs.readFileSync(path.join(__dirname, 'trash.js'), 'utf8');

/**
 * cardBlock 取「装卡片规则的那段媒体块」（断点 2026-12-11 起统一为 899px，与左栏抽屉同）。
 * 注意不能按 `@media (max-width: 899px)` 取**第一块** —— 文件里前面还有左栏抽屉的 899 块。
 */
function cardBlock() {
  const i = css.indexOf('.table.cards-narrow { display: block');
  assert.ok(i > 0, '找不到卡片块');
  const start = css.lastIndexOf('@media', i);
  const end = css.indexOf(String.fromCharCode(10) + '}', i);
  return css.slice(start, end + 2);
}

test('卡片内部按多列排布（auto-fit），不再一格一行', () => {
  const block = cardBlock();
  assert.match(block, /grid-template-columns: repeat\(auto-fit, minmax\(120px, 1fr\)\)/,
    '短字段（卷/大小/时间）必须并排，否则一张卡片 190px 高');
});

test('名称与操作跨整行（按类名而不是列序号，三张表列数不同）', () => {
  const block = cardBlock();
  assert.match(block, /\.table\.cards-narrow td\.name \{ grid-column: 1 \/ -1; \}/);
  assert.match(block, /\.table\.cards-narrow td\.actions \{ grid-column: 1 \/ -1[^}]*\}/);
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

test('卡片化断点与「左栏变抽屉」统一为 899px（否则 761–899 是没人测的缝）', () => {
  // 实测：768px（iPad 竖屏）既不是卡片也不是宽松桌面 ⇒ 云任务表 6 列被迫横向滚动 130px。
  const i = css.indexOf('.table.cards-narrow { display: block');
  const blockStart = css.lastIndexOf('@media', i);
  const media = css.slice(blockStart, i);
  assert.match(media, /@media \(max-width: 899px\)/, '卡片断点必须是 899px');
  // 顶栏收紧仍留在 760（与卡片无关）：该媒体块里第一条必须是 .topbar。
  const topIdx = css.indexOf('@media (max-width: 760px)');
  assert.ok(topIdx > 0, '缺 ≤760px 媒体块');
  const topBlock = css.slice(topIdx, css.indexOf('}', css.indexOf('.topbar {', topIdx)) + 1);
  assert.match(topBlock, /\.topbar \{/, '≤760px 块里应只有顶栏收紧');
});

test('表格主信息列有最小宽度，动作列允许折行（否则名称被压成竖条）', () => {
  // 实测：任务名在 1400px 下只剩 64px、1024px 下 36px 且整表溢出（动作列 nowrap 抢走全部空间）。
  assert.match(css, /\.table td\.name \{ min-width: 180px; \}/);
  const act = css.slice(css.indexOf('.table td.actions {'), css.indexOf('.table td.actions {') + 200);
  assert.match(act, /flex-wrap: wrap/);
  assert.match(act, /min-width: 220px/);
  assert.ok(!/\.table \.actions \{ white-space: nowrap; \}/.test(css), '动作列不得再强制 nowrap');
});

test('接入指引的长值必须能断行（平板两列时曾溢出 55px）', () => {
  assert.match(css, /\.kv-list \.kv \{ display: flex; gap: 8px; min-width: 0; \}/);
  assert.match(css, /\.kv-list \.kv > code, \.kv-list \.kv > span:not\(\.k\) \{ min-width: 0; overflow-wrap: anywhere; \}/);
});

test('卡片里的动作按钮必须左对齐（flex 容器不受 text-align 影响）', () => {
  const block = cardBlock();
  assert.match(block, /\.table\.cards-narrow td\.actions \{ grid-column: 1 \/ -1; text-align: left; justify-content: flex-start; \}/,
    '桌面动作列是 flex-end 右对齐，卡片态必须显式改回 flex-start（否则按钮贴右、与卡片其它行不一致）');
});

test('卡片模式下行键盘导航仍成立（tr 带 tabindex、行内 checkbox 可达）', () => {
  // 断点从 760 提到 899 后，768px（iPad 竖屏）进入卡片模式 —— 行导航依赖 `<tr>`，卡片态仍是 tr。
  assert.match(files, /nameTd\.className = 'clip name'/);
  const kb = require('node:fs').readFileSync(require('node:path').join(__dirname, 'keyboard.js'), 'utf8');
  assert.match(kb, /#v2-file-body tr\[data-name\]/);
  assert.match(kb, /rows\[next\]\.setAttribute\('tabindex', '-1'\)/);
});
