// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console-nav.test.js —— 两域左栏的**结构门禁**（静态断言，不需要浏览器）。
//
// 背景（2026-12-07 信息架构重构）：控制台的「☰ 分区 ▾」下拉浮层换成**左栏**，并把 13 项按域拆成
// 「控制台（运营）」与「系统（基础设施）」两条左栏。结构一旦漂移（新增分区忘了分组 / 忘了 data-i18n /
// 面板与入口不一一对应），交互与可访问性都会静默退化，而 e2e 只覆盖其中几条路径 ⇒ 用静态门禁兜住全量。
//
// 判据：
//   ① 两条左栏（`#v2-cs-nav` / `#v2-sys-nav`）都存在，且每个分组标题后至少有一个分区项（分组不能空）；
//   ② 分组成员与 IA 决策一致（控制台 = 总览/业务；系统 = 存储/网络/健康/身份/设置）；
//   ③ 每个分区项与分组标题都有 `data-i18n`，且 key 都在词典里；
//   ④ 折叠/抽屉声明一致：toggle 带 `aria-controls` 指向本域 nav、初始 `aria-expanded="false"`；
//      折叠按钮初始 `aria-expanded="true"`（默认展开，窄屏由 CSS 变抽屉）；
//   ⑤ 每域「左栏分区项集合」与「该域 panel 内 `[data-cspane]` 集合」**严格相等**。

'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const HTML = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');

/** 取出某条左栏（`#<navId>`）的 HTML 片段（到 `</nav>` 为止）。 */
function railHtml(navId) {
  const start = HTML.indexOf(`<nav class="rail" id="${navId}"`);
  assert.ok(start > 0, `index.html 里找不到 #${navId} 左栏`);
  const end = HTML.indexOf('</nav>', start);
  assert.ok(end > start, `#${navId} 未闭合`);
  return HTML.slice(start, end);
}

/** 分组标题 → 该组的分区项（按 rail-grp-h 顺序切块）。 */
function groups(navId) {
  const nav = railHtml(navId);
  const out = new Map();
  const parts = nav.split('<div class="rail-grp-h"');
  for (const part of parts.slice(1)) {
    const g = part.match(/data-i18n="([^"]+)"/);
    if (!g) { continue; }
    const items = [...part.matchAll(/data-cs="([^"]+)"/g)].map((x) => x[1]);
    out.set(g[1], items);
  }
  return out;
}

/** 词典（zh 一侧的键集合）。 */
function dictKeys() {
  const src = fs.readFileSync(path.join(DIR, 'i18n.js'), 'utf8');
  const m = src.match(/zh:\s*\{([\s\S]*?)\n\s*\},\n\s*en:/);
  assert.ok(m, 'i18n.js 里找不到 zh 词典');
  return new Set([...m[1].matchAll(/'([^']+)':/g)].map((x) => x[1]));
}

/** 某域 panel 内的 pane 集合。 */
function paneSet(domain) {
  const start = HTML.indexOf(`data-panel="${domain}"`);
  assert.ok(start > 0, `找不到 panel ${domain}`);
  const end = HTML.indexOf('</section>', start);
  const seg = HTML.slice(start, end);
  return new Set([...seg.matchAll(/data-cspane="([^"]+)"/g)].map((x) => x[1]));
}

test('两条左栏都存在，且每个分组非空', () => {
  for (const id of ['v2-cs-nav', 'v2-sys-nav']) {
    const g = groups(id);
    assert.ok(g.size >= 2, `${id} 分组过少（${g.size}）`);
    for (const [name, items] of g) {
      assert.ok(items.length > 0, `${id} 的分组 ${name} 为空`);
    }
  }
});

test('分组成员与 IA 决策一致', () => {
  const cs = groups('v2-cs-nav');
  assert.deepStrictEqual(cs.get('csg.overview'), ['overview']);
  // 云端任务已迁到「传输」页（2026-12-09 片 4）⇒ 控制台左栏只剩分享与事项。
  assert.deepStrictEqual(cs.get('csg.business'), ['shares', 'issues']);

  const sys = groups('v2-sys-nav');
  assert.deepStrictEqual(sys.get('csg.storage'), ['volumes', 'cache']);
  assert.deepStrictEqual(sys.get('csg.network'), ['mesh', 'hub']);
  assert.deepStrictEqual(sys.get('csg.health'), ['verify', 'audit']);
  assert.deepStrictEqual(sys.get('csg.identity'), ['access']);
  assert.deepStrictEqual(sys.get('csg.settings'), ['config', 'notify']);
});

test('分区项与分组标题都走 data-i18n，且 key 在词典里', () => {
  const dict = dictKeys();
  for (const id of ['v2-cs-nav', 'v2-sys-nav']) {
    const nav = railHtml(id);
    const main = nav.slice(0, nav.indexOf('<button class="rail-item" data-cs="overview"') >= 0
      ? nav.indexOf('<button class="rail-item" data-cs="overview"')
      : nav.length);
    // 分组标题：每个 rail-grp-h 必须带 data-i18n 且键在词典
    for (const m of nav.matchAll(/<div class="rail-grp-h" data-i18n="([^"]+)"/g)) {
      assert.ok(dict.has(m[1]), `${id} 分组键缺词典：${m[1]}`);
    }
    // 分区项：**文案 span** 必须有 data-i18n（`<span class="rail-txt" data-i18n="cs.x">`）。
    // 为什么不在按钮上（2026-12-10 实测缺陷）：`applyTexts` 用 `textContent=` ⇒ 挂在按钮上会把
    // 图标 span 一起删掉，折叠成 56px 图标栏后整条左栏变成一排**空白按钮**。
    for (const m of nav.matchAll(/data-cs="([^"]+)"[^>]*>\s*<span class="rail-ico"[^>]*>[^<]*<\/span>\s*<span class="rail-txt" data-i18n="([^"]+)"/g)) {
      assert.strictEqual(m[2], 'cs.' + m[1], `${id} 分区 ${m[1]} 的 i18n key 应为 cs.${m[1]}`);
      assert.ok(dict.has(m[2]), `${id} 分区键缺词典：${m[2]}`);
    }
    // 按钮本身**不得**再挂 data-i18n（会删掉图标 span）。
    assert.ok(!/<button class="rail-item"[^>]*data-i18n=/.test(nav), `${id} 的 rail 按钮不得挂 data-i18n`);
    assert.ok(main.length > 0);
  }
});

test('折叠/抽屉声明一致（toggle 指向本域 nav，collapse 默认展开）', () => {
  for (const prefix of ['v2-cs', 'v2-sys']) {
    const navId = `${prefix}-nav`;
    const html = HTML.slice(HTML.indexOf(`id="${navId}"`) - 400, HTML.indexOf(`id="${navId}"`) + 400);
    assert.ok(html.includes(`aria-controls="${navId}"`), `${prefix} 左栏附近应有 aria-controls=${navId}`);
    const toggle = HTML.slice(HTML.indexOf(`id="${prefix}-nav-toggle"`) - 200,
      HTML.indexOf(`id="${prefix}-nav-toggle"`) + 300);
    assert.ok(/aria-expanded="false"/.test(toggle), `${prefix}-nav-toggle 初始应 aria-expanded=false`);
    assert.ok(toggle.includes(`aria-controls="${navId}"`), `${prefix}-nav-toggle 应指向 ${navId}`);
    const collapse = HTML.slice(HTML.indexOf(`id="${prefix}-rail-collapse"`) - 240,
      HTML.indexOf(`id="${prefix}-rail-collapse"`) + 260);
    assert.ok(/aria-expanded="true"/.test(collapse), `${prefix}-rail-collapse 初始应 aria-expanded=true`);
  }
});

test('左栏分区项与内容面板一一对应（每域）', () => {
  for (const [id, domain] of [['v2-cs-nav', 'console'], ['v2-sys-nav', 'system']]) {
    const items = new Set();
    for (const list of groups(id).values()) { list.forEach((x) => items.add(x)); }
    const panes = paneSet(domain);
    assert.deepStrictEqual([...items].sort(), [...panes].sort(),
      `${domain} 域：左栏项 ${JSON.stringify([...items].sort())} 与面板 ${JSON.stringify([...panes].sort())} 不一致`);
  }
});
