// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// crumb_lang.test.js：面包屑必须用**当前语言**的分区名，且不得出现内部键名。
//
// 缺陷（2026-12-10 真实浏览器实测）：中文界面显示 `Console / shares`。
// 两个原因叠在一起：
//   ① 用 `v2i18n.text()`（= zh→en 查表，**不看当前语言**）翻译中文常量 ⇒ 中文模式下变英文；
//   ② 分区名选择器写成 `.rail-txt`，而 rail 项里并没有该元素 ⇒ 回退成内部键名 `shares`。
// 正确做法：两个名字都从**已渲染的 DOM**（顶部导航标签 / 左栏项）取，天然跟随语言。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('面包屑从 DOM 取域名与分区名（不查表、不硬编码翻译）', () => {
  assert.match(src, /function crumbText\(domain, name\)/);
  assert.match(src, /\.nav\[data-route="' \+ domain \+ '"\]/, '域名必须取自顶部导航项');
  assert.match(src, /\.rail \[data-cs="' \+ name \+ '"\]/, '分区名必须取自左栏项');
  assert.ok(!/I\.text\(dn\)/.test(src), '不得再用 v2i18n.text() 翻译中文常量（它只做 zh→en 查表）');
  // 静态左栏项里有 `aria-hidden` 的图标字形，必须取 `.rail-txt`（否则面包屑混进 `⚯`）。
  assert.match(src, /item\.querySelector\('\.rail-txt'\)/, '分区名必须优先取 .rail-txt（跳过图标）');
});

test('切语言后重算面包屑（否则停留在旧语言）', () => {
  assert.match(src, /addEventListener\('v2:lang'/, '必须监听 v2:lang 重算面包屑');
  const i = src.indexOf("addEventListener('v2:lang'");
  const seg = src.slice(i, i + 900);
  // 两域都要重算：非当前域的面包屑留在 DOM 里（隐藏），只重算当前域会让英文模式残留中文。
  assert.match(seg, /crumbText\('console'/, '语言切换要重算控制台面包屑');
  assert.match(seg, /crumbText\('system'/, '语言切换要重算系统面包屑');
});

test('面包屑的域名取自标签 span（避免把计数徽标读进名字）', () => {
  assert.match(src, /querySelector\('\.nav\[data-route="' \+ domain \+ '"\] \[data-i18n\]'\)/);
});
