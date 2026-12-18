// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// convergence.test.js：同一语义只允许一份实现（2026-12-13 收敛）。
//
// 收敛前的重复：
//  - **状态横幅**：9 个视图各抄一份逐字相同的 `banner(text, kind, tech)`（只差 boxId），
//    另有 3 处直接 `v2banner.show(el(id), …)` —— 共 12 份实现、三种参数顺序；
//  - **模板替换**：`config-console.tp` / `trash.tpText` / `cache-pools-format.cacheTp` 三份同形实现。
//
// 判据：渲染实现只在 `banner.js`；视图只允许 `bind`（固定目标）/ `writeById`（运行时目标）；
// 模板替换只在 `dom.tp`（`cache-pools-format.js` 因被 v1 页面加载保留唯一兜底，内部优先委托）。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const v2Sources = () => fs.readdirSync(DIR).filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'));

test('状态横幅渲染只在 banner.js（视图不得直接调 v2banner.show）', () => {
  const bad = [];
  for (const n of v2Sources()) {
    if (n === 'banner.js') { continue; }
    if (fs.readFileSync(path.join(DIR, n), 'utf8').includes('v2banner.show(')) { bad.push(n); }
  }
  assert.deepStrictEqual(bad, [], '这些文件仍在直接调用 v2banner.show（应改用 bind/writeById）:' + bad.join(','));
  const banner = fs.readFileSync(path.join(DIR, 'banner.js'), 'utf8');
  for (const sig of ['function show(box, text, opts)', 'function bind(id)', 'function writeById(id, text, kind, tech, extra)']) {
    assert.ok(banner.includes(sig), 'banner.js 缺 ' + sig);
  }
});

test('模板替换只在 dom.tp（视图不得再定义 tp/tpText/cacheTp）', () => {
  const bad = [];
  for (const n of v2Sources()) {
    // i18n.js 是**提供方**（`v2i18n.tp` 就是权威实现，dom.tp 只是缺 i18n 时的回退）；
    // dom.js 是回退实现处。其余文件一律不得自定义。
    if (n === 'dom.js' || n === 'i18n.js') { continue; }
    const src = fs.readFileSync(path.join(DIR, n), 'utf8');
    if (/function\s+(tp|tpText|cacheTp)\s*\(/.test(src)) { bad.push(n); }
  }
  assert.deepStrictEqual(bad, [], '这些文件仍自定义模板替换（应使用 dom.tp）:' + bad.join(','));
  // 共享脚本（v1+v2）保留唯一兜底，但必须优先委托 dom.tp
  const cache = fs.readFileSync(path.join(DIR, '..', 'shared', 'cache-pools-format.js'), 'utf8');
  assert.match(cache, /if \(typeof window !== 'undefined' && window\.v2dom && window\.v2dom\.tp\)/,
    'cache-pools-format 必须优先委托 dom.tp（v1 页面才会走本地兜底）');
});

test('trash 计数走模板，且切语言时重算（applyTexts 扫不到模板产物）', () => {
  const trash = fs.readFileSync(path.join(DIR, 'trash.js'), 'utf8');
  assert.match(trash, /function renderTrashCount\(\)/);
  assert.match(trash, /tpText\('\{\{n\}\} \/ \{\{total\}\} 项（卷 \{\{vol\}\}）'/);
  assert.match(trash, /window\.addEventListener\('v2:lang', function \(\) \{ renderTrashCount\(\); \}\)/);
  const dict = fs.readFileSync(path.join(DIR, 'i18n.js'), 'utf8');
  assert.ok(dict.includes('"{{n}} 项":'), '缺「{{n}} 项」词条');
});
