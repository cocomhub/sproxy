// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// i18n-coverage.test.js：**v2 全部 JS 里的用户可见中文必须在词典里**（node --test 门禁）。
//
// 动机（2026-12-01）：`applyTexts` 只是「事后翻译已渲染的 DOM」—— 只要 JS 里写死的中文
// 不在词典里，英文模式下就一定会漏。实测起点：**424 条**文案未进词典
// （`error-text.js` 27、`volume-drawer.js` 39、`volumes-console.js` 27、`settings.js` 26 …）。
//
// 判据：v2 全部 JS 里出现的**中文文本段**（HTML 片段按标签切开后的纯文本）必须能命中词典
// （含数字归一成 `#` 的模板形态，以及「前缀 + 变量 + 后缀」的拼接形态），
// 或在 ALLOW 里登记「为什么不是用户可见文案」并写明理由。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const NL = String.fromCharCode(10);
const CJK = /[\u4e00-\u9fa5]/;

/** 扫描面：v2 下全部非测试 JS（新增视图自动纳入，不需要改这张表）。 */
function scanTargets() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))
    // i18n.js 自身就是词典：它的中文字面量是**译文本身**，不是待翻译的源码文案。
    .filter((n) => n !== 'i18n.js')
    .sort();
}

/**
 * 白名单：**不是用户可见文案**的中文字面量（仅作比较值/键名/日志）。每条必须写理由。
 * 注意「用户可见但还没翻译」**不允许**放进来 —— 那是缺陷，要补词条。
 */
const ALLOW = {
  // 目前为空：说明扫描面内所有中文都已进词典。
  // 加条目时务必写清「为什么用户看不到」。
};

/**
 * 模块级豁免：整文件的字面量都不是用户可见渲染文案。每条必须写理由。
 */
const MODULE_ALLOW = {
  'keyboard.js': 'PAIRS 里的 keys 是命令面板的**搜索关键词**（中英混排便于模糊匹配），不是渲染文案'
};

function readDict() {
  const src = fs.readFileSync(path.join(DIR, 'i18n.js'), 'utf8');
  const m = src.match(/var ZH2EN = \{([\s\S]*?)\n  \};/);
  assert.ok(m, 'i18n.js 里找不到 ZH2EN');
  const keys = new Set();
  for (const kv of m[1].matchAll(/^\s*"([^"]+)":/gm)) {
    keys.add(kv[1]);
    // 数字归一形态：`（>255）` → `（>#）`
    keys.add(kv[1].replace(/[0-9]+(?:\.[0-9]+)?/g, '#'));
  }
  return keys;
}

/** 去掉注释行，避免把说明文字当文案。 */
function stripComments(src) {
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
  const out = new Set();
  const strRe = new RegExp("'([^'\\\\" + NL + "]*)'", 'g');
  for (const m of src.matchAll(strRe)) {
    const lit = m[1];
    if (!CJK.test(lit)) { continue; }
    // 未闭合的开标签（字符串里被截断，如 `<textarea id="…" rows="4"`）也要切掉。
    const text = lit.replace(/<[^>]*>?/g, NL);
    for (const seg of text.split(NL)) {
      const t = seg.trim();
      if (t && CJK.test(t)) { out.add(t); }
    }
  }
  return out;
}

test('门禁自身有效：能读到词典与全部 JS', () => {
  const dict = readDict();
  assert.ok(dict.size > 400, `词典过小（${dict.size}），可能读错文件`);
  const targets = scanTargets();
  assert.ok(targets.length >= 30, `扫描面过窄（${targets.length} 个 JS），可能读错目录`);
});

test('v2 全部 JS 的用户可见中文必须在词典里', () => {
  const dict = readDict();
  const missing = [];
  for (const f of scanTargets()) {
    if (Object.prototype.hasOwnProperty.call(MODULE_ALLOW, f)) { continue; }
    const src = stripComments(fs.readFileSync(path.join(DIR, f), 'utf8'));
    for (const seg of visibleSegments(src)) {
      // 数字归一后再比对：词典里的模板是 `（>#）`，源码字面量是 `（>255）`。
      if (dict.has(seg) || dict.has(seg.replace(/[0-9]+(?:\.[0-9]+)?/g, '#'))) { continue; }
      if (Object.prototype.hasOwnProperty.call(ALLOW, seg)) { continue; }
      missing.push(`${f}: ${seg}`);
    }
  }
  assert.deepStrictEqual(missing, [],
    'v2 JS 里有中文文案不在词典中（英文模式必然漏翻）：' + NL + '  '
    + missing.join(NL + '  ')
    + NL + '修法：补 ZH2EN 词条；若确实不是用户可见文案，在 ALLOW 里写明理由');
});

test('ALLOW / MODULE_ALLOW 每一条都必须有理由', () => {
  for (const [k, v] of Object.entries(ALLOW)) {
    assert.ok(v && v.trim().length >= 4, `ALLOW["${k}"] 必须写明理由`);
  }
  for (const [k, v] of Object.entries(MODULE_ALLOW)) {
    assert.ok(v && v.trim().length >= 4, `MODULE_ALLOW["${k}"] 必须写明理由`);
  }
});

test('共享工具模块 format.js 的时长/大小格式化不编造数值', () => {
  const src = fs.readFileSync(path.join(DIR, '..', 'shared', 'format.js'), 'utf8');
  // formatDuration 必须存在（问题列表用它显示「已存在多久」「下次重试」）。
  assert.ok(/function formatDuration/.test(src), 'format.js 必须提供 formatDuration');
  // 并必须对负数/非数返回 —（不能编造 0）。
  assert.ok(/formatDuration[\s\S]*?v < 0[\s\S]*?return '—'/.test(src),
    'formatDuration 对负数必须返回 —（不能编造 0）');
});
