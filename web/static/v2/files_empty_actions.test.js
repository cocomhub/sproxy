// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// files_empty_actions.test.js：空目录必须给**可执行出路**（上传 / 新建目录）。
//
// 缺陷（2026-12-13 浏览器实测）：空目录只显示一句「此目录为空，可上传文件或新建目录。」，
// 却没有任何按钮 —— 首次使用最容易卡在这里（`0 / 0 项` + 一大片空白）。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const actions = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
const view = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');

test('空态区域提供两个出路按钮', () => {
  assert.match(html, /id="v2-files-empty-upload"/, '上传文件按钮');
  assert.match(html, /id="v2-files-empty-mkdir"/, '新建目录按钮');
  assert.match(html, /id="v2-files-state"[\s\S]{0,1200}id="v2-files-empty-upload"/, '必须放在状态条里');
});

test('两个按钮委托到既有动作（不得另写一套上传/建目录）', () => {
  const seg = actions.slice(actions.indexOf("el('v2-files-empty-upload')"), actions.indexOf("el('v2-files-empty-upload')") + 520);
  assert.match(seg, /el\('v2-upload-open'\)/, '上传委托到工具栏按钮');
  assert.match(seg, /el\('v2-mkdir'\)/, '新建目录委托到工具栏按钮');
  // 反向：不得出现第二份 mkdir 实现
  assert.strictEqual((actions.match(/function mkdir\(/g) || []).length, 1, 'mkdir 只能有一份实现');
});

test('只在「真的空」时显示（搜索 0 匹配不出上传按钮）', () => {
  // 判据 = 真的空 && 无 tech 标记 && **选中了具体卷**（聚合视图不允许上传/建目录 ⇒ 不出按钮，
  // 否则点击只弹「请先选择具体卷」；2026-12-15 实测）。
  assert.match(view, /var isEmptyDir = kind === 'empty' && !tech && !!state\.volume;/, '判据：empty 且无 tech 标记且已选卷');
  assert.match(view, /eUp\.hidden = !isEmptyDir/, '上传按钮跟随判据');
  assert.match(view, /eMk\.hidden = !isEmptyDir/, '新建目录按钮跟随判据');
});
