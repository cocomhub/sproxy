// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// i18n-coverage.test.js：**共享工具模块里的中文字面量必须在词典里**（node --test 门禁）。
//
// 动机（2026-12-01）：`error-text.js` / `files-ops.js` / `count.js` / `copy.js` / `confirm.js`
// 是**所有视图共用**的文案出口（错误提示、路径校验、部分加载标注、复制诊断、确认框）。
// 它们的文案是 JS 里写死的中文常量，`applyTexts` 只是"事后翻译已渲染的 DOM"——
// 只要这几个模块的文案不在词典里，英文模式下就一定会漏（实测 52 条未进词典）。
//
// 判据：这些模块里出现的**中文文本段**（HTML 片段按标签切开后的纯文本）必须能命中词典，
// 或者是白名单里登记过的「带变量前缀」（由 `tp()` 前缀匹配覆盖）／非用户可见噪音。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;

/** 必须全覆盖的共享文案模块（新增同类模块时加进来）。 */
const SHARED = ['error-text.js', 'files-ops.js', 'count.js', 'copy.js', 'confirm.js'];

/**
 * 白名单：命中「前缀 + 变量」形态，由 `tp()` 的前缀匹配覆盖，不需要精确词条。
 * 每条都必须写理由（空理由判失败）。
 */
const PREFIX_ALLOW = {
  '单段名称过长（>255）': '模板「（>#）」已登记，运行时按数字归一命中',
  '路径过长（>1024）': '模板「（>#）」已登记，运行时按数字归一命中',
  '目录层级过深（>64）': '模板「（>#）」已登记，运行时按数字归一命中',
  '名称过长（>255）': '模板「（>#）」已登记，运行时按数字归一命中'
};

function readDict() {
  const src = fs.readFileSync(path.join(DIR, 'i18n.js'), 'utf8');
  const m = src.match(/var ZH2EN = \{([\s\S]*?)\n  \};/);
  assert.ok(m, 'i18n.js 里找不到 ZH2EN');
  const keys = new Set();
  for (const kv of m[1].matchAll(/^\s*"([^"]+)":/gm)) {
    keys.add(kv[1]);
  }
  // 模板形态（含数字）也要按「数字归一成 #」比对，否则 `（>255）` 永远算缺。
  for (const k of [...keys]) {
    keys.add(k.replace(/[0-9]+(?:\.[0-9]+)?/g, '#'));
  }
  return keys;
}

/** 去掉注释行，避免把说明文字当文案。 */
function stripComments(src) {
  const NL = String.fromCharCode(10);
  return src
    .split(NL)
    .filter((ln) => {
      const t = ln.trim();
      return !(t.startsWith('//') || t.startsWith('*') || t.startsWith('/*') || t.startsWith('*/'));
    })
    .join(NL);
}

/** 从单引号字符串字面量里抽出「会变成文本节点」的片段（HTML 按标签切开）。 */
function visibleSegments(src) {
  const NL = String.fromCharCode(10);
  const out = new Set();
  const strRe = new RegExp("'([^'\\\\" + NL + "]*)'", 'g');
  for (const m of src.matchAll(strRe)) {
    const lit = m[1];
    if (!/[\u4e00-\u9fa5]/.test(lit)) { continue; }
    const text = lit.replace(/<[^>]*>/g, NL);
    for (const seg of text.split(NL)) {
      const t = seg.trim();
      if (t && /[\u4e00-\u9fa5]/.test(t)) { out.add(t); }
    }
  }
  return out;
}

test('门禁自身有效：能读到词典与共享模块', () => {
  const dict = readDict();
  assert.ok(dict.size > 400, `词典过小（${dict.size}），可能读错文件`);
  for (const f of SHARED) {
    assert.ok(fs.existsSync(path.join(DIR, f)), `共享模块缺失：${f}`);
  }
});

test('共享模块的中文文案必须在词典里（或登记为前缀模板）', () => {
  const dict = readDict();
  const missing = [];
  for (const f of SHARED) {
    const src = stripComments(fs.readFileSync(path.join(DIR, f), 'utf8'));
    for (const seg of visibleSegments(src)) {
      if (dict.has(seg)) { continue; }
      if (Object.prototype.hasOwnProperty.call(PREFIX_ALLOW, seg)) { continue; }
      missing.push(`${f}: ${seg}`);
    }
  }
  assert.deepStrictEqual(missing, [],
    '共享工具模块里有中文文案不在词典中（英文模式必然漏翻）：' + String.fromCharCode(10) + '  '
    + missing.join(String.fromCharCode(10) + '  ')
    + String.fromCharCode(10) + '修法：补 ZH2EN 词条，或在 PREFIX_ALLOW 里写明为何由 tp() 前缀匹配覆盖');
});

test('PREFIX_ALLOW 每一条都必须有理由', () => {
  for (const [k, v] of Object.entries(PREFIX_ALLOW)) {
    assert.ok(v && v.trim().length >= 4, `PREFIX_ALLOW["${k}"] 必须写明理由`);
  }
});
