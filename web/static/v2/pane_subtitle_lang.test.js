// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// pane_subtitle_lang.test.js：控制台/系统的页副标题必须「域 / 分区」且跟随语言。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：副标题恒为「/ 概览」（系统域恒为「/ 基础设施」），
// 而另有一条面包屑显示「控制台 / 分享链接」—— 同一处两个说法，副标题是**错的**。
// 根因：旧实现用 `v2i18n.text()`（zh→en 查表，**不看当前语言**）翻译中文常量，
// 分区名还取错选择器（`.rail-txt` 在运行期 rail 上有/无不一致）⇒ 显示 `Console / shares`。
// 修法：删掉重复的面包屑，副标题从**已渲染 DOM**（导航标签 span / 左栏 `.rail-txt`）取名。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');

test('副标题从 DOM 取域名与分区名（不查表、不硬编码翻译）', () => {
  assert.match(src, /function paneSubtitleText\(domain, name\)/);
  assert.match(src, /\.nav\[data-route="' \+ domain \+ '"\]/, '域名必须取自顶部导航项');
  assert.match(src, /\.rail \[data-cs="' \+ name \+ '"\]/, '分区名必须取自左栏项');
  assert.match(src, /item\.querySelector\('\.rail-txt'\)/, '分区名必须优先取 .rail-txt（跳过图标）');
  assert.ok(!/I\.text\(dn\)/.test(src), '不得再用 v2i18n.text() 翻译中文常量（它只做 zh→en 查表）');
});

test('写副标题时标记 dynamic（否则切语言被静态说明覆盖回「/ 概览」）', () => {
  const i = src.indexOf('function setPaneSubtitle');
  assert.ok(i > 0, '缺少 setPaneSubtitle');
  const seg = src.slice(i, i + 500);
  assert.match(seg, /sub\.dataset\.dynamic = '1'/, '必须标记 dynamic');
});

test('切语言后重算副标题', () => {
  const i = src.indexOf("addEventListener('v2:lang'");
  assert.ok(i > 0, '必须监听 v2:lang');
  const seg = src.slice(i, i + 1600); // 窗口要够宽：v2:lang 里还有「最近操作」/任务详情的重渲染
  // 必须**按当前路由**重算：离开控制台后 domainName 仍是旧值（只在 setPane 更新），
  // 不看 hash 会把文件页的副标题写成「控制台 / 分享链接」（实测）。
  assert.match(seg, /h\.indexOf\('#\/console'\) === 0/, '语言切换要先看当前路由是否控制台');
  assert.match(seg, /setPaneSubtitle\('console', pane\)/, '控制台路由用当前分区重算');
  assert.match(seg, /setPaneSubtitle\('system', pane\)/, '系统路由用当前分区重算');
});

test('重复的面包屑已删除（同一处只保留一个位置标签）', () => {
  assert.ok(!html.includes('v2-cs-crumb'), 'index.html 不应再有控制台面包屑');
  assert.ok(!html.includes('v2-sys-crumb'), 'index.html 不应再有系统面包屑');
  assert.ok(!css.includes('.section-crumb'), '样式也应删除（死样式）');
  assert.ok(!src.includes('crumbText'), 'console.js 不应再有旧面包屑函数');
});
