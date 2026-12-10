// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// toggles_aria.test.js：主题/密度两个切换按钮的语义必须一致（动作 + 状态）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：密度按钮有 `aria-pressed`（且 label 还会随
// 状态翻转成「切换到舒适密度」），而主题按钮**没有** `aria-pressed` —— 同一对切换按钮
// 两种语义，读屏用户不知道当前是亮还是暗。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const i18n = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
const kb = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');

test('主题按钮也暴露 aria-pressed（与密度一致）', () => {
  assert.match(i18n, /var tb = document\.getElementById\('v2-theme-toggle'\);/);
  assert.match(i18n, /tb\.setAttribute\('aria-pressed', theme === 'dark' \? 'true' : 'false'\);/);
});

test('两个按钮的 aria-label 都描述「按下去会变成什么」并随状态翻转', () => {
  assert.match(i18n, /theme === 'dark' \? '切换到亮色主题' : '切换到暗色主题'/);
  assert.match(i18n, /dense \? '切换到舒适密度' : '切换到紧凑密度'/);
});

test('密度切换后要重算属性（否则 label/pressed 停在旧状态）', () => {
  assert.match(kb, /function toggleDensity\(\)[\s\S]*?window\.v2i18n\.applyAttrs\(\)/);
  assert.match(kb, /function toggleTheme\(\)[\s\S]*?window\.v2i18n\.applyAttrs\(\)/);
});
