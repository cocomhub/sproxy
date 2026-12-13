// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// load_more_focus.test.js：「加载更多」之后焦点必须落在**新加载的第一行**。
//
// 缺陷（2026-12-13 浏览器实测，243 项列表）：点「加载更多」后按钮随「没有更多」隐藏，
// 焦点掉到 `<body>` —— 键盘用户按 Enter 加载完，位置丢失，要从页首重新 Tab。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');

test('加载更多：记录「焦点是否在按钮上」与「新数据起始索引」', () => {
  assert.match(src, /state\.focusAfterAppend = \(document\.activeElement === more\) \? state\.files\.length : null;/);
  assert.match(src, /focusAfterAppend: null,/, 'state 必须声明该字段');
});

test('追加完成后把焦点放到新加载的第一行', () => {
  assert.match(src, /var firstNew = state\.files\[state\.focusAfterAppend\];/);
  assert.match(src, /dA\.setRowFocus\(el\('v2-file-body'\), 'data-name', firstNew\.name\);/);
});
