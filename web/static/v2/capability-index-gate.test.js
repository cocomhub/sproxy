// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// capability-index-gate.test.js：**能力模块必须在能力矩阵里登记**（node --test 门禁）。
//
// 动机（2026-12-01，用户明示纪律）：项目已有 `docs/webui-capabilities.md` 作为 v2 前端
// 能力矩阵（提供方 = 唯一实现）。但「表里写了」不等于「有人查」——
// 本轮实测：`latest.js` 早已提供 `v2latest.track()`，我却在 `files-inspector.js` 里
// **又写了一份** `gen/nextGen/isCurrent`，因为没人知道那张表存在。
//
// 判据：
//   1. `web/static/v2/` 下每个**导出公共 API**（`root.v2xxx =` 或 `module.exports`）的模块，
//      必须在 `docs/webui-capabilities.md` 中出现（登记「它是能力」）；
//   2. 反向：能力矩阵里登记为 `web/static/v2/<file>.js` 的文件必须存在（防表漂移）。
//
// 视图文件（无公共导出）不在本门禁范围 —— 它们是消费方，见能力矩阵末段说明。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const NL = String.fromCharCode(10);
const DOC = path.join(DIR, '..', '..', '..', 'docs', 'webui-capabilities.md');

/** 视图模块（消费方，无公共导出）：不要求登记。新增视图请加到这里并说明。 */
const VIEWS = new Set([
  'files-view.js', 'files-actions.js', 'files-inspector.js', 'volume-drawer.js',
  'preview.js', 'transfer.js', 'trash.js', 'console.js', 'settings.js',
  'access-console.js', 'audit-console.js', 'config-console.js', 'mesh-console.js',
  'notify-console.js', 'shares-console.js', 'verify-console.js', 'volumes-console.js',
]);

function modules() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))
    .filter((n) => !VIEWS.has(n))
    .sort();
}

function exportsPublic(src) {
  return /module\.exports/.test(src) || /root\.v2[A-Za-z]+\s*=/.test(src);
}

test('门禁自身有效：能读到能力矩阵文档', () => {
  assert.ok(fs.existsSync(DOC), '能力矩阵文档缺失：' + DOC);
  const doc = fs.readFileSync(DOC, 'utf8');
  assert.ok(doc.length > 3000, '能力矩阵文档过短，可能读错文件');
  assert.ok(modules().length >= 20, '能力模块过少（' + modules().length + '），扫描面可疑');
});

test('每个导出公共 API 的模块都必须在能力矩阵里登记', () => {
  const doc = fs.readFileSync(DOC, 'utf8');
  const missing = [];
  for (const f of modules()) {
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    if (!exportsPublic(src)) { continue; }
    if (!doc.includes('/' + f)) { missing.push(f); }
  }
  assert.deepStrictEqual(missing, [],
    '这些模块导出了公共 API 但未登记到 docs/webui-capabilities.md'
    + '（能力矩阵必须完整，否则下一个人会重复实现它）：' + NL + '  ' + missing.join(NL + '  ')
    + NL + '修法：在能力表加一行（能力 / 提供方 / 关键 API / 约定），或加入本文件的 VIEWS。');
});

test('能力矩阵里提到的 v2 文件必须存在（防表漂移）', () => {
  const doc = fs.readFileSync(DOC, 'utf8');
  const refs = [...doc.matchAll(/web\/static\/v2\/([\w.-]+\.js)/g)].map((m) => m[1]);
  const uniq = [...new Set(refs)];
  const gone = uniq.filter((f) => !fs.existsSync(path.join(DIR, f)));
  assert.deepStrictEqual(gone, [],
    '能力矩阵登记了不存在的文件（表已漂移）：' + NL + '  ' + gone.join(NL + '  '));
});
