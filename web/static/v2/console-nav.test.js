// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console-nav.test.js —— 控制台分区栏的**结构门禁**（静态断言，不需要浏览器）。
//
// 背景（2026-12-03 交互审计）：分区栏从「190px 常驻左栏 + 13 项平铺」改为「折叠浮层 +
// 6 个分组」。结构一旦漂移（新增分区忘了分组 / 忘了 data-i18n / 忘了默认收起），
// 交互与可访问性都会静默退化，而 e2e 只覆盖其中几条路径 ⇒ 用静态门禁兜住全量。
//
// 判据：
//   ① 每个 `data-cs` 分区项必须有 `data-cs-group` 祖先（分组不能漏）；
//   ② 每个分区项与分组标题必须有 `data-i18n`（否则英文模式残留中文）；
//   ③ 这些 key 必须都在词典里；
//   ④ 折叠语义：`#v2-cs-nav` 默认 `hidden`，切换按钮 `aria-expanded="false"`
//      + `aria-controls` 指向面板（声明与初始状态一致）；
//   ⑤ 面板里每个分区项在 index.html 中都恰有一个，且与 `[data-cspane]` 一一对应
//      （面板有项但没内容 / 有内容但没入口，都是缺陷）。

'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const HTML = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');

/** 取出 `#v2-cs-nav` 面板的 HTML 片段（到 `</nav>` 为止）。 */
function navHtml() {
  const start = HTML.indexOf('<nav class="cs-nav"');
  assert.ok(start > 0, 'index.html 里找不到 .cs-nav 面板');
  const end = HTML.indexOf('</nav>', start);
  assert.ok(end > start, '.cs-nav 未闭合');
  return HTML.slice(start, end);
}

/** 面板内的分组（group name → 该组的分区项）。 */
function groups() {
  const nav = navHtml();
  const out = new Map();
  const re = /<div class="cs-grp" data-cs-group="([^"]+)">([\s\S]*?)(?=<div class="cs-grp"|$)/g;
  for (const m of nav.matchAll(re)) {
    const items = [...m[2].matchAll(/data-cs="([^"]+)"/g)].map((x) => x[1]);
    out.set(m[1], items);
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

test('每个分区项都有分组，且分组非空', () => {
  const g = groups();
  assert.ok(g.size >= 5, `分组过少（${g.size}），可能解析错结构`);
  for (const [name, items] of g) {
    assert.ok(items.length > 0, `分组 ${name} 是空的（应当删掉或补项）`);
  }
  const all = [...g.values()].flat();
  assert.strictEqual(all.length, 13, `分区项总数 ${all.length}，期望 13`);
  assert.strictEqual(new Set(all).size, 13, '分区项有重复');
});

test('分组语义：总览/业务/存储/健康/网络/设置 各自归属正确', () => {
  const g = groups();
  const expect = {
    overview: ['overview'],
    business: ['tasks', 'shares'],
    storage: ['volumes', 'cache'],
    health: ['issues', 'verify', 'audit'],
    network: ['mesh', 'hub'],
    settings: ['config', 'notify', 'access']
  };
  for (const [name, items] of Object.entries(expect)) {
    assert.deepStrictEqual(g.get(name), items, `分组 ${name} 的成员不符（顺序也参与断言）`);
  }
  assert.strictEqual(g.size, Object.keys(expect).length, '出现了未登记的分组');
});

test('分区项与分组标题都走 data-i18n，且 key 在词典里', () => {
  const nav = navHtml();
  const keys = dictKeys();
  for (const m of nav.matchAll(/data-i18n="([^"]+)"/g)) {
    assert.ok(keys.has(m[1]), `data-i18n="${m[1]}" 不在词典里（英文模式会残留中文）`);
  }
  // 每个分区按钮必须带 data-i18n（否则只有分组标题被翻译）。
  for (const m of nav.matchAll(/<button[^>]*data-cs="([^"]+)"[^>]*>/g)) {
    assert.ok(/data-i18n="/.test(m[0]), `分区 ${m[1]} 缺少 data-i18n`);
  }
});

test('折叠语义：面板默认 hidden，切换按钮声明一致', () => {
  const navTag = navHtml().match(/<nav[^>]*>/)[0];
  assert.ok(/\bhidden\b/.test(navTag), '面板必须默认 hidden（否则又变成常驻占位）');
  assert.ok(/id="v2-cs-nav"/.test(navTag), '面板缺少 id="v2-cs-nav"');

  const btn = HTML.match(/<button[^>]*id="v2-cs-nav-toggle"[^>]*>/);
  assert.ok(btn, '缺少分区切换按钮 #v2-cs-nav-toggle');
  assert.ok(/aria-expanded="false"/.test(btn[0]), '切换按钮必须初始 aria-expanded="false"');
  assert.ok(/aria-controls="v2-cs-nav"/.test(btn[0]), 'aria-controls 必须指向面板');
});

test('面板项与内容面板一一对应（有入口就有内容，反之亦然）', () => {
  const items = [...navHtml().matchAll(/data-cs="([^"]+)"/g)].map((x) => x[1]).sort();
  const panes = [...HTML.matchAll(/data-cspane="([^"]+)"/g)].map((x) => x[1]).sort();
  assert.deepStrictEqual(items, panes, '分区入口与内容面板不一致（会出现点不开 / 进不去的分区）');
});
