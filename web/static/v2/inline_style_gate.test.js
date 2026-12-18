// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// inline_style_gate.test.js —— 门禁：index.html 不得出现任何内联 `style` 属性。
//
// 2026-12-18：由「禁止内联 width」升级为「禁止一切内联样式」。
// 背景：index.html 曾长期靠 `style="…"` 逐处写样式（2026-12-17 实测 278 处）。内联样式
// 压过一切非重要作者规则、无法被媒体查询 / 主题 token 覆盖、无法被统一下沉治理。
// 经两批收敛（#2498 收宽度类、本次收其余一次性内联）已清零，本门禁防回归。
//
// 范围：本门禁只读 index.html。JS 运行时拼串产生的**动态值**（颜色 / 尺寸由数据决定，
// 如云任务表格、二维码像素）不在范围内——那些无法收进静态类，属合理例外。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const html = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');

/** 去掉块注释（注释里会引用 `.w-N` 这类名字，不过滤会有假绿）。 */
function stripComments(src) {
  return src.replace(/\/\*[\s\S]*?\*\//g, '');
}

test('index.html 不出现任何内联 style 属性（样式一律走类）', () => {
  const offenders = [];
  for (const m of html.matchAll(/style="([^"]*)"/g)) { offenders.push(m[1]); }
  assert.deepStrictEqual(offenders, [],
    'index.html 出现内联样式（内联压过一切非重要规则，且无法被媒体查询 / 主题 token 覆盖）：\n  '
    + offenders.join('\n  ')
    + '\n修法：改用 components.css 的工具类（.fs-*/.mt-*/.w-*/…）或新增语义类；'
    + '确有运行时动态值才允许内联，并在本门禁登记为显式例外。');
});

test('index.html 用到的宽度类在 components.css 里有定义（防「类名存在但无规则」）', () => {
  const css = stripComments(fs.readFileSync(path.join(DIR, 'components.css'), 'utf8'));
  const used = new Set();
  for (const m of html.matchAll(/class="([^"]*)"/g)) {
    for (const c of m[1].split(/\s+/)) {
      if (/^(w-\d+|w-shrink|table-fixed|drawer-wide)$/.test(c)) { used.add(c); }
    }
  }
  assert.ok(used.size >= 10, `应扫到 ≥10 个宽度类，实际 ${used.size}（HTML 解析可能出错）`);
  const missing = [...used].filter((c) => !new RegExp('\\.' + c + '\\s*\\{').test(css));
  assert.deepStrictEqual(missing, [],
    '这些宽度类在 index.html 里用到但 components.css 没有规则：'
    + missing.join('、') + '（只加类不写样式不会报错）');
});
