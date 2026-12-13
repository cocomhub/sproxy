// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// row_focus_restore.test.js：表重渲染后焦点必须回到**原控件的同一位置**，且媒体控件自己吃方向键。
//
// 缺陷（2026-12-13 真实浏览器实测）：
//  1. 传输页每 5s 轮询重建任务表 ⇒ 焦点从行内「详情」按钮**降级成整行**（TR）：
//     再按 Enter 触发的是行主操作，不是刚才那个按钮；
//  2. 文件页点「刷新」⇒ 焦点直接掉到 <body>（键盘用户要从头 Tab 十几下）；
//  3. 预览里聚焦 `<video>` 按 ←/→ ⇒ 被预览的「上一张/下一张」抢走，**直接换了文件**
//     （用户想快退，结果丢了当前视频）。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const dom = fs.readFileSync(path.join(__dirname, 'dom.js'), 'utf8');
const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const filesView = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const preview = fs.readFileSync(path.join(__dirname, 'preview.js'), 'utf8');

test('dom 提供「行 + 行内控件」的捕获/恢复（不是只记行键）', () => {
  assert.match(dom, /function captureRowFocus\(tbody, attr\)/);
  assert.match(dom, /function restoreRowFocus\(tbody, attr, cap\)/);
  // 签名必须包含 data-action/class，才能在重建后认出「同一个按钮」
  assert.match(dom, /function elemSignature\(row, el\)/);
  assert.match(dom, /n\.getAttribute\('data-action'\)/);
  // 恢复顺序：先回行内控件，找不到才退回整行
  assert.match(dom, /var target = peers\[cap\.focus\.idx\];/);
  assert.match(dom, /return setRowFocus\(tbody, attr, cap\.key\);/);
});

test('任务表与事项表用 capture/restore（不再用只记行的 rowFocusKey）', () => {
  assert.match(consoleSrc, /kDom\.captureRowFocus\(tbody, 'data-task-id'\)/);
  assert.match(consoleSrc, /kDom\.restoreRowFocus\(tbody, 'data-task-id', keepRow\)/);
  assert.match(consoleSrc, /iDomK\.captureRowFocus\(tbody, 'data-issue-id'\)/);
  assert.match(consoleSrc, /rDom\.restoreRowFocus\(tbody, 'data-issue-id', keepRow\)/);
  assert.ok(!/kDom\.rowFocusKey\(tbody, 'data-task-id'\)/.test(consoleSrc), '不得再退化成只记行键');
});

test('文件页刷新后恢复焦点（此前掉到 body）', () => {
  assert.match(filesView, /var keepFocus = \(d0 && d0\.captureRowFocus\) \? d0\.captureRowFocus\(el\('v2-file-body'\), 'data-name'\) : null;/);
  assert.match(filesView, /dk\.restoreRowFocus\(body, 'data-name', state\.keepFocus\)/);
  assert.match(filesView, /keepFocus: null,/, 'state 必须声明该字段');
});

test('预览：媒体控件自己吃方向键（seek/音量），预览不得抢', () => {
  const i = preview.indexOf("document.addEventListener('keydown'");
  const body = preview.slice(i, preview.indexOf('});', i));
  assert.match(body, /\^\(VIDEO\|AUDIO\)\$/, '必须排除 VIDEO/AUDIO');
  // 排除判断必须在 ArrowLeft/Right 分支之前
  assert.ok(body.indexOf('VIDEO|AUDIO') < body.indexOf("e.key === 'ArrowLeft'"), '排除要早于切换逻辑');
});
