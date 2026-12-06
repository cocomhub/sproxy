// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// form_labels_gate.test.js —— 门禁：输入控件必须有可访问名称。
//
// 为什么（2026-12-05）：静态 HTML 的输入框基本都有 `<label for>` 或包裹式 label（扫描后只剩 1 处，
// 已修）；但**运行时创建**的控件没人管 —— 规则表每行 4 个输入框、模式下拉、处置说明输入框全无名称，
// 读屏用户只听到「编辑框」却不知道在填哪一列（placeholder 不算 label：输入后即消失）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const DIR = __dirname;
const NL = '\n';

function sources() {
  return fs.readdirSync(DIR).filter((n) => n.endsWith('.js') && !n.endsWith('.test.js')).sort();
}

test('createElement(input|select|textarea) 后必须设 aria-label / aria-labelledby（或包裹 label）', () => {
  const bad = [];
  for (const f of sources()) {
    const lines = fs.readFileSync(path.join(DIR, f), 'utf8').split(NL);
    for (let i = 0; i < lines.length; i++) {
      const m = /createElement\('(input|select|textarea)'\)/.exec(lines[i]);
      if (!m) { continue; }
      const tag = m[1];
      const blk = lines.slice(i, i + 12).join(NL);
      if (/aria-label|aria-labelledby/.test(blk)) { continue; }
      // 复选框由外层 <label> 包裹（隐式关联，label 文本即名称）⇒ 不需要 aria-label。
      // 判据看**上方**几行：先 createElement('label')，后面才 appendChild(cb)。
      const above = lines.slice(Math.max(0, i - 6), i).join(NL);
      if (tag === 'input' && /\.type = 'checkbox'/.test(blk) &&
          above.indexOf("createElement('label')") !== -1) {
        continue;
      }
      bad.push(f + ':' + (i + 1) + ' <' + tag + '> 无 aria-label');
    }
  }
  assert.deepStrictEqual(bad, [],
    '动态创建的输入控件必须有可访问名称（placeholder 不算）：' + NL + '  ' + bad.join(NL + '  '));
});

test('静态 HTML 的输入控件都有 label 关联（for=/包裹式/aria-label）', () => {
  const html = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');
  const wrapped = new Set();
  for (const block of html.matchAll(/<label\b[^>]*>([\s\S]*?)<\/label>/g)) {
    for (const im of block[1].matchAll(/<(?:input|select|textarea)\b([^>]*)>/g)) {
      const idm = /\bid="([^"]+)"/.exec(im[1]);
      if (idm) { wrapped.add(idm[1]); }
    }
  }
  const forLabels = new Set([...html.matchAll(/<label[^>]*\bfor="([^"]+)"/g)].map((mm) => mm[1]));
  const bad = [];
  for (const im of html.matchAll(/<(input|select|textarea)\b([^>]*)>/g)) {
    const attrs = im[2];
    if (/type="hidden"/.test(attrs)) { continue; }
    if (/aria-label|aria-labelledby/.test(attrs)) { continue; }
    const idm = /\bid="([^"]+)"/.exec(attrs);
    const id = idm ? idm[1] : '';
    if (id && (wrapped.has(id) || forLabels.has(id))) { continue; }
    bad.push(id || '(无 id)');
  }
  assert.deepStrictEqual(bad, [], '静态输入控件缺 label 关联：' + bad.join(', '));
});
