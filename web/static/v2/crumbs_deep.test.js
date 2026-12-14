// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// crumbs_deep.test.js：深层目录与超长段名的面包屑契约。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：20 层目录时面包屑逐段铺开占满整行、把表格挤下去，
// 中间段几乎不会被点；单段极长（100+ 字符 / 长中文）时没有折叠也没有悬停全名的途径。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const view = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
const i18n = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('段数超过阈值时折叠中间段（保留首页 + 最后两段）', () => {
  assert.match(view, /var CRUMB_COLLAPSE_AT = 5;/);
  assert.match(view, /var collapsed = !state\.crumbsOpen && all\.length > CRUMB_COLLAPSE_AT;/);
  assert.match(view, /var hidden = all\.slice\(1, all\.length - 2\);/);
  assert.match(view, /var tail = all\.slice\(all\.length - 2\);/);
});

test('折叠按钮可点、可键盘操作，并声明 aria-expanded / aria-label', () => {
  assert.match(view, /b\.className = 'crumb-more'/);
  assert.match(view, /b\.textContent = '…'/);
  assert.match(view, /b\.setAttribute\('aria-expanded', 'false'\)/);
  assert.match(view, /b\.setAttribute\('aria-label', txt\)/);
  assert.match(view, /b\.addEventListener\('click'/, '必须能点击展开');
  // 展开后焦点移到第一个被揭示的段（键盘用户不必从头 Tab）。
  assert.match(view, /a\.setAttribute\('data-revealed', '1'\)/);
  assert.match(view, /first\.focus\(\)/);
});

test('展开状态按路径记忆，换目录回到折叠态', () => {
  assert.match(view, /if \(state\.crumbKey !== subdir\) \{ state\.crumbKey = subdir; state\.crumbsOpen = false; \}/);
  assert.match(view, /crumbKey: null, crumbsOpen: false/);
});

test('每段都带 title（长段被折叠/换行时仍可看全名），且可任意断行', () => {
  // 根段 title 按当前语言生成（applyAttrs 早于渲染，不自己翻会留中文）；其余段直接给全名。
  // 选中具体卷时根段是**卷名（数据）** ⇒ 不翻译（volRoot）。
  assert.match(view, /a\.title = \(!volRoot && c\.path === '' && I && I\.tp\) \? I\.tp\(c\.label\) : c\.label;/);
  assert.match(css, /\.crumbs a, \.crumbs \.crumb-more \{ overflow-wrap: anywhere; \}/);
  assert.match(css, /\.crumbs \.crumb-more \{/, '折叠按钮必须有可见样式（否则像纯文本点不了）');
});

test('折叠说明文案进词典（英文模式不出现中文）', () => {
  assert.match(i18n, /"展开全部 \{\{n\}\} 层路径": "Show all \{\{n\}\} path levels"/);
});
