// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// css-class-gate.test.js：**JS 用到的 class 必须在 CSS 里有定义**（node --test 门禁）。
//
// 动机（2026-12-01 审计，3 个死类）：
//   - `.pv-open` / `.dr-open`：预览/抽屉打开时加在 body 上，本意锁滚动 —— CSS 里没有
//     ⇒ 背景页面仍可滚动（滚轮/触摸穿透到背后列表），类名形同虚设；
//   - `.card-title`：卷抽屉分区标题（2 处）⇒ 退化成默认 div。
//
// 为什么必须门禁：只加类不写样式**不会报错**，也不会让 DOM 断言失败 —— 只有在真浏览器里
// 读计算样式才看得出来（本仓已有 e2e 断言这几个类，但 e2e 只覆盖被点到的路径）。
//
// 判据：`web/static/v2/*.js` 里出现的 class 名（className= / classList.add / class="…"）
// 必须在 `components.css` / `tokens.css` 里有对应规则；白名单放行「由 JS 自己消费」的类
// （如 `up-row` 的 `data-state` 变体已由 CSS 覆盖、或纯状态钩子）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;

/**
 * 白名单：**不要求**有 CSS 规则、或样式由 CSS 通过其它选择器覆盖的类。
 * 每条必须写明理由（空理由会被判失败）。
 */
const ALLOW = {
  // 状态钩子：CSS 用 `.up-row[data-state=...]` 覆盖，类名本身不需要规则。
  'up-row': '状态由 [data-state] 属性选择器覆盖',
  // 仅作 JS 查询用（无视觉语义）。
  'is-open': '仅 JS 查询标记',
  'pv-stage': '仅 JS 查询标记',
  'toast-text': '由父级 .toast 提供视觉',
  'dr-tab': '由 [aria-selected] 属性选择器提供视觉',
  'sortable': '由 th 默认样式 + .sort-mark 提供视觉',
  'more-toggle': '由 .btn 提供视觉',
  'more-menu': '由 .more-actions 提供视觉',
  'nav': '由 .sidebar nav 选择器覆盖',
  'cb': '由 .cb 规则覆盖（别名）'
};

function readJS() {
  const out = [];
  for (const n of fs.readdirSync(DIR)) {
    if (!n.endsWith('.js') || n.endsWith('.test.js')) { continue; }
    out.push({ name: n, src: fs.readFileSync(path.join(DIR, n), 'utf8') });
  }
  return out;
}

/**
 * 去掉块注释（**必须过滤**，2026-12-01 实测漏报）：注释里会出现 `.card-title`
 * 这样的反引号引用；不过滤时删掉真正的规则后门禁仍把注释里的名字当成「已定义」⇒ 假绿。
 *
 * 用字符串切分而非正则：正则里的闭合序列转义在多种工具链/脚本里都容易写坏（本轮实锤两次）。
 */
function stripComments(src) {
  const parts = [];
  let rest = src;
  for (;;) {
    const start = rest.indexOf('/*');
    if (start < 0) { parts.push(rest); break; }
    parts.push(rest.slice(0, start));
    const end = rest.indexOf('*/', start + 2);
    if (end < 0) { break; }
    rest = rest.slice(end + 2);
  }
  return parts.join('');
}

function readCSS() {
	// **必须剥掉注释**（2026-12-01 实测漏报）：注释里会出现 `.card-title` 这样的引用，
	// 若不过滤，删掉真正的规则后门禁仍把注释里的 `.card-title` 当成「已定义」⇒ 假绿。
	return ['components.css', 'tokens.css']
		.map((n) => path.join(DIR, n))
		.filter((p) => fs.existsSync(p))
		.map((p) => stripComments(fs.readFileSync(p, 'utf8')))
		.join('\n');
}

/** 从 JS 源码里抽取 class 名。 */
function classesIn(src) {
  const out = new Set();
  const patterns = [
    /className\s*=\s*'([^']+)'/g,
    /classList\.(?:add|toggle|remove)\(\s*'([^']+)'/g,
    /class="([^"]+)"/g
  ];
  for (const re of patterns) {
    let m;
    while ((m = re.exec(src)) !== null) {
      for (const c of m[1].split(/\s+/)) {
        if (c && !c.includes('$')) { out.add(c); }
      }
    }
  }
  return out;
}

test('门禁自身有效：能扫到 JS 与 CSS', () => {
  const js = readJS();
  const css = readCSS();
  assert.ok(js.length >= 20, `应扫到 ≥20 个 v2 JS 文件，实际 ${js.length}`);
  assert.ok(css.length > 5000, `CSS 过短（${css.length}），可能读错文件`);
});

test('JS 用到的 class 必须有 CSS 定义（或有登记理由）', () => {
  const css = readCSS();
  const defined = new Set();
  // 提取 `.foo` 形式的类选择器（含伪类/属性选择器前的部分）。
  for (const m of css.matchAll(/\.([A-Za-z][\w-]*)/g)) { defined.add(m[1]); }

  const missing = [];
  for (const { name, src } of readJS()) {
    for (const c of classesIn(src)) {
      if (defined.has(c)) { continue; }
      if (Object.prototype.hasOwnProperty.call(ALLOW, c) && ALLOW[c].trim()) { continue; }
      missing.push(`${name}: .${c}`);
    }
  }
  assert.deepStrictEqual(missing, [],
    '这些 class 被 JS 使用但 CSS 里没有定义（只加类不写样式不会报错，只能靠真机看）：\n  '
    + missing.join('\n  ')
    + '\n修法：补 CSS 规则，或在 css-class-gate.test.js 的 ALLOW 里写清「为什么不需要」');
});

test('ALLOW 表每一条都必须有理由（防空登记）', () => {
  for (const [k, v] of Object.entries(ALLOW)) {
    assert.ok(v && v.trim().length >= 4, `ALLOW["${k}"] 必须写明理由`);
  }
});
