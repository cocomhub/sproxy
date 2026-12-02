// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// i18n.test.js：语言切换的**双向可逆**与**模板查表**（node --test，纯函数级）。
//
// 为什么需要：v2 的翻译走「按文本查表」而不是在源码里埋 key，因此有两个容易静默坏掉的点：
//   ① 切 en 时把中文缓存覆盖成英文 ⇒ 切回中文丢字（本仓实测出现过 files 34→24）；
//   ② 「模板 + 数字」文案（`全部卷 0`、`0 / 0 项`）无法精确命中词典 ⇒ 永远不翻译。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const SRC = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
const NL = String.fromCharCode(10);

/** 取脚本里的某个内部函数体（保持与生产同一份实现，不复制逻辑）。 */
function grabFn(name) {
  // 用字符串定位而不是正则：函数体里含 `{`/`\.` 等，转义在不同工具链下极易写坏（本轮实锤）。
  const head = 'function ' + name + '(';
  const start = SRC.indexOf(head);
  assert.ok(start >= 0, `i18n.js 里找不到 function ${name}`);
  // 缩进 2 空格的闭合花括号是这些内部函数的结尾。
  const end = SRC.indexOf(NL + '  }', start);
  assert.ok(end > start, `function ${name} 没有找到结尾`);
  return SRC.slice(start, end + 4);
}

/** 取 ZH2EN 词典（正则抠出键值对）。 */
function grabDict() {
  const m = SRC.match(/var ZH2EN = \{([\s\S]*?)\n  \};/);
  assert.ok(m, 'i18n.js 里找不到 ZH2EN');
  const dict = {};
  for (const kv of m[1].matchAll(/^\s*"([^"]+)":\s*"([^"]*)",\s*$/gm)) {
    dict[kv[1]] = kv[2];
  }
  return dict;
}

test('词典可解析且规模合理', () => {
  const dict = grabDict();
  const n = Object.keys(dict).length;
  assert.ok(n > 200, `ZH2EN 词条过少（${n}），可能解析错了`);
});

test('模板查表：数字归一成 # 后匹配，并按顺序填回', () => {
  const fn = grabFn('lookup');
  const lookup = new Function('ZH2EN', 'text', fn.slice(fn.indexOf('{') + 1, fn.lastIndexOf('}')));
  const dict = { '全部卷': 'All volumes', '全部卷 #': 'All volumes #', '# / # 项': '# / # items' };
  assert.strictEqual(lookup(dict, '全部卷'), 'All volumes', '精确匹配优先');
  assert.strictEqual(lookup(dict, '全部卷 0'), 'All volumes 0', '模板匹配 + 数字填回');
  assert.strictEqual(lookup(dict, '3 / 7 项'), '3 / 7 items', '多个数字按顺序填回');
  assert.strictEqual(lookup(dict, '完全未知'), '', '未命中返回空串');
});

test('生产词典里必须有模板词条（防「全部卷 0」这类永远不翻译）', () => {
  const dict = grabDict();
  for (const k of ['# / # 项', '全部卷 #']) {
    assert.ok(dict[k], `词典缺少模板词条 ${k}（带数字的文案会永远保持中文）`);
  }
});

test('文本采集只取直属文本节点（不得回退 textContent）', () => {
  const fn = grabFn('textOf');
  const body = fn.slice(fn.indexOf('{') + 1, fn.lastIndexOf('}'));
  assert.ok(!/return out \|\| n\.textContent/.test(body),
    'textOf 不得回退到 textContent：会把子元素文本（数字/文件名）算进来，导致半中半英或写坏子节点');
  assert.ok(/createTextNode|nodeType !== 3|nodeType === 3/.test(body), 'textOf 必须按 nodeType 取文本节点');
});

test('applyTexts 使用「上次写入」标记（保证可逆 + 与业务 JS 共存）', () => {
  assert.ok(/dataset\.i18nLast/.test(SRC), 'applyTexts 必须记录 data-i18n-last，否则切回中文会丢字');
  assert.ok(/dataset\.zh\b/.test(SRC) && /dataset\.en\b/.test(SRC), '必须同时缓存中英两侧');
});
