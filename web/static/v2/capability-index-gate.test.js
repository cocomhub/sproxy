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

/** parseCapabilityRows 解析能力表数据行：{ provider, api }（provider 取该行第一个 v2 文件）。 */
function parseCapabilityRows(doc) {
  const rows = [];
  const lineRe = /^\|\s*(.+?)\s*\|\s*(.+?)\s*\|\s*(.+?)\s*\|\s*(.*?)\s*\|\s*$/gm;
  let m;
  while ((m = lineRe.exec(doc)) !== null) {
    const providerCell = m[2];
    const apiCell = m[3];
    const pm = providerCell.match(/web\/static\/v2\/([\w.-]+\.js)/);
    if (!pm) { continue; } // 非 v2 模块行（如 pkg/** 能力或表头/分隔行）
    rows.push({ provider: pm[1], api: apiCell });
  }
  return rows;
}

test('能力矩阵的「关键 API」必须真的在提供方里定义（防表与实现漂移）', () => {
  const doc = fs.readFileSync(DOC, 'utf8');
  const rows = parseCapabilityRows(doc);
  assert.ok(rows.length >= 10, '解析到的能力行过少（' + rows.length + '），表格格式可能变了');
  const bad = [];
  for (const r of rows) {
    const file = path.join(DIR, r.provider);
    if (!fs.existsSync(file)) { continue; } // 由另一条用例负责报「文件不存在」
    const src = fs.readFileSync(file, 'utf8');
    // 只校验 `v2Xxx.member` 形态（`v2Xxx` 单独出现 = 全局名，无需再查成员）。
    const refs = [...r.api.matchAll(/`(v2[A-Za-z]+)\.([A-Za-z_][\w]*)/g)];
    for (const [, global, member] of refs) {
      if (!src.includes(global)) {
        bad.push(r.provider + ': 缺全局 ' + global);
        continue;
      }
      const defined = new RegExp('\\b' + member + '\\s*[:=]|function\\s+' + member + '\\b').test(src);
      if (!defined) { bad.push(r.provider + ': 未定义成员 ' + member); }
    }
  }
  assert.deepStrictEqual(bad, [],
    '能力矩阵登记的关键 API 在提供方里找不到（表已漂移，下一个人会照着表去找一个不存在的方法）：'
    + NL + '  ' + bad.join(NL + '  '));
});

test('能力矩阵「关键 API」门禁自测：解析与匹配都有效', () => {
  const rows = parseCapabilityRows(
    '| 能力 | 提供方 | 关键 API | 约定 |' + NL +
    '| --- | --- | --- | --- |' + NL +
    '| 甲 | `web/static/v2/x.js` | `v2x.run(a)` / `.stale()` | 说明 |' + NL +
    '| 乙 | `pkg/server/y` | 不是前端能力 | 说明 |' + NL);
  assert.strictEqual(rows.length, 1, '只应解析出 v2 提供方的行');
  assert.strictEqual(rows[0].provider, 'x.js');
  const refs = [...rows[0].api.matchAll(/`(v2[A-Za-z]+)\.([A-Za-z_][\w]*)/g)];
  assert.strictEqual(refs.length, 1, '只应抓第一个 `v2Xxx.member` 形态');
  assert.strictEqual(refs[0][1], 'v2x');
  assert.strictEqual(refs[0][2], 'run');
  assert.ok(new RegExp('\\brun\\s*[:=]').test('  run: function () {}'), '应识别对象成员定义');
  assert.ok(!new RegExp('\\brun\\s*[:=]').test('  runner: 1'), '相似前缀不算');
});

/** definitions 收集「某全局在哪些文件里被赋值」（`root.v2X =` / `window.v2X =` / `g().v2X =`）。 */
function definitions() {
  const map = new Map();
  for (const f of fs.readdirSync(DIR)) {
    if (!f.endsWith('.js') || f.endsWith('.test.js')) { continue; }
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    const re = /(?:window|root|self|globalThis)\.(v2[A-Za-z]+)\s*=(?!=)/g;
    let m;
    while ((m = re.exec(src)) !== null) {
      const name = m[1];
      if (!map.has(name)) { map.set(name, []); }
      const list = map.get(name);
      if (list.indexOf(f) === -1) { list.push(f); }
    }
  }
  return map;
}

test('公共全局（v2xxx）只能有一个定义文件（防「同一能力两份实现，后加载者生效」）', () => {
  const defs = definitions();
  assert.ok(defs.size >= 10, '扫描到的公共全局过少（' + defs.size + '），扫描面可疑');
  const dup = [];
  for (const [name, files] of defs) {
    if (files.length <= 1) { continue; }
    if (Object.prototype.hasOwnProperty.call(GLOBAL_DEF_ALLOW, name)) { continue; }
    dup.push(name + ' ← ' + files.join(', '));
  }
  assert.deepStrictEqual(dup, [],
    '这些公共全局被多个文件定义（同一能力两份实现 ⇒ 谁后加载谁生效，且没人知道用的是哪份）：'
    + NL + '  ' + dup.join(NL + '  ')
    + NL + '修法：只保留能力模块里的那一份定义；消费方调用内部局部函数即可。');
});

/**
 * GLOBAL_DEF_ALLOW 是「允许多处定义」的白名单（必须写理由）。
 * 例：同一模块的 UMD 双导出（`root.v2x = factory()` + `module.exports = factory()` 不算重复）。
 */
const GLOBAL_DEF_ALLOW = {
  // `v2toastCore` 由 toast.js 同时挂 `v2toast` 与 `v2toastCore` 两个名字（不同语义：展示 vs 内核），
  // 同一文件内多次赋值不算重复（本门禁按文件去重）。
};

test('公共全局唯一性门禁自测：识别重复定义、放行同名同文件', () => {
  const tmp = 'window.v2a = 1;' + NL + 'root.v2a = 2;' + NL + 'window.v2b = 3;'
    + NL + "if (window.v2c === 'function') {}" + NL + 'if (root.v2d == 1) {}';
  const names = [...tmp.matchAll(/(?:window|root|self|globalThis)\.(v2[A-Za-z]+)\s*=(?!=)/g)].map((m) => m[1]);
  assert.deepStrictEqual(names, ['v2a', 'v2a', 'v2b'], '应识别多种挂载前缀；`===`/`==` 比较不算定义');
  // 按文件去重：同一文件多次赋值只算一次。
  const uniq = [...new Set(names)];
  assert.deepStrictEqual(uniq, ['v2a', 'v2b']);
});

test('视图不得**重新定义**能力模块的公共全局（兜底请放调用点）', () => {
  // 反面教材（#1767）：`files-actions.js` 把内部**委派垫片**赋给 `window.v2toast`，
  // 于是 toast 有了两份实现 —— 谁后加载谁生效，且垫片在 toast.js 未加载时只 console.warn
  // （静默失败，掩盖装配错误）。
  //
  // 注意：视图**实例句柄**（如 `window.v2filesView`，只此一处定义、供其它视图调用）是合法的；
  // 本用例只禁止「能力模块已拥有的全局」被视图再次赋值。
  const capGlobals = new Set();
  for (const f of fs.readdirSync(DIR)) {
    if (!f.endsWith('.js') || f.endsWith('.test.js') || VIEWS.has(f)) { continue; }
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    for (const m of src.matchAll(/(?:window|root|self|globalThis)\.(v2[A-Za-z]+)\s*=(?!=)/g)) {
      capGlobals.add(m[1]);
    }
  }
  assert.ok(capGlobals.size >= 10, '能力模块导出的全局过少（' + capGlobals.size + '），扫描面可疑');

  const bad = [];
  for (const f of VIEWS) {
    const file = path.join(DIR, f);
    if (!fs.existsSync(file)) { continue; }
    const src = fs.readFileSync(file, 'utf8');
    for (const m of src.matchAll(/(?:window|root|self|globalThis)\.(v2[A-Za-z]+)\s*=(?!=)/g)) {
      if (capGlobals.has(m[1])) { bad.push(f + ' → ' + m[1]); }
    }
  }
  assert.deepStrictEqual(bad, [],
    '视图重新定义了能力模块的公共全局（同一能力两份实现，后加载者生效）：' + NL + '  ' + bad.join(NL + '  ')
    + NL + '修法：删掉赋值，调用本地 helper（多数已委派到能力模块）。');
});

test('视图全局赋值门禁自测：识别赋值、放行比较', () => {
  const re = /(?:window|root|self|globalThis)\.(v2[A-Za-z]+)\s*=(?!=)/g;
  assert.deepStrictEqual([...`window.v2toast = x;`.matchAll(re)].map((m) => m[1]), ['v2toast']);
  assert.deepStrictEqual([...`if (window.v2toast === f) {}`.matchAll(re)], [], '比较不算赋值');
  assert.deepStrictEqual([...`if (window.v2toast == null) {}`.matchAll(re)], [], '宽松比较也不算');
});
