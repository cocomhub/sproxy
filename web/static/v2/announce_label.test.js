// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// announce_label.test.js：路由/分区切换的播报必须用**用户看得见的名字**，不能念内部标识符。
//
// 缺陷（2026-12-10 真实浏览器实测）：读屏播报是「已切换到 system」「控制台分区：shares」——
// 内部键名既听不懂也搜不到（界面上的文字是「系统」「分享链接」）；英文模式下还会把
// 计数徽标念进去（「Switched to Files6」）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const kb = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');

test('播报的 route/section 名字从 DOM 取（labelOf），不再拼内部标识符', () => {
  assert.ok(!/announce\('已切换到 ' \+ route\)/.test(kb), '不得播报内部路由名');
  assert.ok(!/announce\('控制台分区：' \+ name\)/.test(kb), '不得播报内部分区键名');
  assert.match(kb, /function labelOf\(sel, fallback\)/);
  assert.match(kb, /say\('已切换到 \{\{name\}\}'/, '必须用带占位符的整句（i18n.tp 才能翻）');
});

test('labelOf 只取标签 span（不把计数徽标/图标读进名字）', () => {
  // 静态左栏项里图标是 `aria-hidden` 的 span.rail-ico ⇒ 必须先取 `.rail-txt`。
  assert.match(kb, /var lab = n\.querySelector\('\.rail-txt'\) \|\| n\.querySelector\('\[data-i18n\]'\) \|\| n;/);
});

test('播报文案进词典（英文模式输出英文）', () => {
  const i18n = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
  assert.match(i18n, /"已切换到 \{\{name\}\}": "Switched to \{\{name\}\}"/);
});
