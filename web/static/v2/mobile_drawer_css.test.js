// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// mobile_drawer_css.test.js：窄屏「分区抽屉」不能被旧的「隐藏侧栏」规则压掉。
//
// 缺陷背景（2026-12-10 真实浏览器实测，600px）：点「☰ 分区」后 `aria-expanded` 变 true，
// 但左栏仍是 `display:none` —— 旧的窄屏规则写了 `.rail { display: none; }`（为顶层导航
// 改用横向条），把**分区左栏**（`.section-shell > .rail`）也一起隐藏了；抽屉靠
// `transform: translateX(-100%)` + `[data-rail-open="true"] { transform: none }` 显示，
// 但 display:none 优先级更高 ⇒ 移动端无法切换分区。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');

test('窄屏隐藏的只是顶层导航（.shell > .rail），不是分区左栏', () => {
  assert.match(css, /\.shell > \.rail \{ display: none; \}/);
  // 裸 `.rail { display: none; }` 会把分区左栏也隐藏 ⇒ 抽屉永远打不开。
  assert.ok(!/(^|\n)\s*\.rail \{ display: none; \}/.test(css),
    '不得有裸 .rail{display:none}（会把分区抽屉一起隐藏）');
});

test('分区抽屉的开合由 transform 决定（关闭 translateX(-100%) / 打开 none）', () => {
  assert.match(css, /\.section-shell\[data-rail-open="true"\] \.rail \{ transform: none; \}/);
  assert.match(css, /\.rail \{[\s\S]*?transform: translateX\(-100%\)/);
});

test('抽屉遮罩必须有样式且 [hidden] 时不显示', () => {
  assert.match(css, /\.rail-backdrop \{/);
  assert.match(css, /\.rail-backdrop\[hidden\] \{ display: none; \}/);
});
