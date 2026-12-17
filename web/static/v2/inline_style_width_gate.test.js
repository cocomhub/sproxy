// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// inline_style_width_gate.test.js —— 门禁：index.html 不得再有内联宽度声明（`width:`）。
//
// 背景（2026-12-18 债收口）：index.html 曾有 **100 处** `style="width:…"`（88 处在 `<th>` 列宽、
// 其余在工具条筛选框 / 抽屉）。列宽是**布局的单一事实**，散落在 84 行里既难审计、也无法用
// 媒体查询覆盖（内联天然压过一切非重要作者规则）。收进 `.w-N`（N 即 px 值）/ `.w-shrink`
// （表格动作列的 1% 收缩技巧）/ `.table-fixed` / `.drawer-wide` 后，宽度集中在 components.css 一处。
//
// 判据（二态合一，缺一即假绿）：
//   1. index.html 的任一 `style="…"` 属性值都不得含 `width` 声明；
//   2. index.html 用到的宽度类（`w-N` / `w-shrink` / `table-fixed` / `drawer-wide`）必须在
//      components.css 里有规则 —— 防「类名写了但没样式」（只加类不写规则不会报错，只能真机看）。
//
// 修法：用 `.w-N`（components.css 工具类）或按语义加类；需要新宽度值时在工具类区补一个，
// 不要退回内联。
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

test('index.html 不出现内联 width 声明（宽度一律走 .w-N / .w-shrink 类）', () => {
  const offenders = [];
  for (const m of html.matchAll(/style="([^"]*)"/g)) {
    if (/width\s*:/.test(m[1])) { offenders.push(m[1]); }
  }
  assert.deepStrictEqual(offenders, [],
    'index.html 出现内联宽度声明（内联压过一切非重要规则，且无法被媒体查询覆盖）：\n  '
    + offenders.join('\n  ')
    + '\n修法：改用 components.css 的 .w-N（N 即 px 值）/ .w-shrink（表格动作列 1% 收缩）；'
    + '需要新值就在工具类区补一个，别退回内联。');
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
