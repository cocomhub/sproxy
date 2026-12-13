// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// keyboard_rows.test.js：行键盘导航与「关闭的抽屉不可 Tab 进入」的契约。
//
// 缺陷背景（2026-12-11 真实浏览器实测）：
//   1. 传输页每 5 秒轮询**整体重建**任务行 ⇒ 键盘用户刚用 `j` 定位到第 N 行，下一轮刷新
//      `.row-focus` 消失、焦点掉回 `<body>`，再按 `j` 又从第 1 行开始（位置被定时器周期性抹掉）。
//   2. 行导航只认 vim 风格 `j/k`：按 ↑/↓ 毫无反应（绝大多数用户的第一反应），长列表也无法回首/末行。
//   3. 回收站页 `j` 静默无效（行上没有 `data-name`，且 `#/trash` 落到了**隐藏的文件表**分支）；
//      事项表（25 行 × 2 按钮）没有任何行光标，只能 Tab 几十次。
//   4. 抽屉关闭后仍可 Tab 进入：`aria-hidden` 只影响读屏，**不移出 Tab 序列** ⇒ 焦点走进屏幕
//      右侧（x≈1797）的不可见按钮。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const kb = read('keyboard.js');
const dom = read('dom.js');
const consoleSrc = read('console.js');
const trash = read('trash.js');
const html = read('index.html');

test('行焦点跨重渲染保留（dom 提供 key/set，console 两处表都接）', () => {
  assert.match(dom, /function rowFocusKey\(tbody, attr\)/);
  assert.match(dom, /function setRowFocus\(tbody, attr, key\)/);
  // 只在焦点确实在表内时返回键：否则后台刷新会抢走搜索框的焦点。
  assert.match(dom, /if \(ae && ae !== document\.body && tbody\.contains\(ae\)\)/);
  // 2026-12-13：升级为 capture/restore（记「行 + 行内控件」，避免焦点从按钮降级成整行）。
  assert.match(dom, /function captureRowFocus\(tbody, attr\)/);
  assert.match(dom, /function restoreRowFocus\(tbody, attr, cap\)/);
  assert.match(consoleSrc, /kDom\.captureRowFocus\(tbody, 'data-task-id'\)/);
  assert.match(consoleSrc, /kDom\.restoreRowFocus\(tbody, 'data-task-id', keepRow\)/);
  assert.match(consoleSrc, /iDomK\.captureRowFocus\(tbody, 'data-issue-id'\)/);
  assert.match(consoleSrc, /restoreRowFocus\(tbody, 'data-issue-id', keepRow\)/);
});

test('↑/↓ 与 Home/End 走同一套行导航，且只在已有键盘行时接管', () => {
  assert.match(kb, /if \(\(ev\.key === 'ArrowDown' \|\| ev\.key === 'ArrowUp'\) && focusedRow\(\)\) \{/);
  assert.match(kb, /if \(\(ev\.key === 'Home' \|\| ev\.key === 'End'\) && focusedRow\(\)\) \{/);
  // 唯一实现：j/k、↑/↓、Home/End 都必须走 focusRowAt。
  assert.match(kb, /function focusRowAt\(idx\)/);
  assert.match(kb, /focusRowAt\(clampIndex\(next, rows\.length\)\)/);
  // 帮助面板可发现（否则用户只知道 j/k）。
  assert.match(kb, /keys: 'j \/ k \/ ↑ \/ ↓'/);
  assert.match(kb, /keys: 'Home \/ End'/);
});

test('回收站与事项表都有行光标语义（不再「别的页有效、这页静默失效」）', () => {
  // 2026-12-12：路由 → 行集合收敛到 listSpec()（与全选/批量删除的能力声明同源）。
  assert.match(kb, /#\/trash[\s\S]{0,80}rows: '#v2-trash-body tr\[data-name\]'/);
  assert.match(kb, /#\/console\/issues[\s\S]{0,80}rows: '#v2-cs-issues tr\[data-issue-id\]'/);
  // 键处理器的作用域必须同步包含这两页（否则 activeRows 有行、按键却不进分支）：
  // 现在统一由 `spec.rows` 决定，键处理与行集合共用同一份声明。
  assert.match(kb, /if \(spec\.rows\) \{/);
  // 回收站行要带键与可读标签。
  assert.match(trash, /tr\.setAttribute\('data-name', e\.rel \|\| e\.name \|\| ''\);/);
  assert.match(trash, /tr\.setAttribute\('data-row-label',/);
  // 事项行要带 data-issue-id（行键）+ 可读标签（不要念 uuid）。
  assert.match(consoleSrc, /tr\.setAttribute\('data-issue-id', it\.id\);/);
  assert.match(consoleSrc, /tr\.setAttribute\('data-row-label', issueKindLabel\(it\.kind\)/);
});

test('Enter 只触发**无副作用或可逆**的主操作', () => {
  // 事项：复制诊断（无副作用）；回收站：恢复（可逆）。彻底删除是破坏性动作，必须显式点按钮。
  assert.match(kb, /var diag = row\.querySelector\('\[data-issue-action="copy-diagnostic"\]'\);/);
  assert.match(kb, /var restore = row\.querySelector\('\[data-trash-restore\]'\);/);
  assert.ok(!/data-trash-purge/.test(kb), 'Enter 不得触发「彻底删除」');
});

test('关闭的抽屉不可 Tab 进入（inert），打开时解除', () => {
  // HTML 默认关闭态 = inert。
  assert.match(html, /id="v2-drawer"[^>]*inert/);
  assert.match(html, /id="v2-vdrawer"[^>]*inert/);
  const fi = read('files-inspector.js');
  assert.match(fi, /drawer\.removeAttribute\('inert'\);/);
  assert.match(fi, /drawer\.setAttribute\('inert', ''\);/);
  const vd = read('volume-drawer.js');
  assert.match(vd, /d\.removeAttribute\('inert'\);/);
  assert.match(vd, /d\.setAttribute\('inert', ''\);/);
  // 顺序纪律：先 releaseTrap（把焦点还给触发者）再 inert，否则焦点丢到 body。
  const closeIdx = fi.indexOf("drawer.setAttribute('inert', '')");
  const relIdx = fi.lastIndexOf('state.releaseTrap();', closeIdx);
  assert.ok(relIdx > 0 && relIdx < closeIdx, 'close() 必须先 release 再 inert');
});
