// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// util-layer.test.js：**工具层依赖纪律**门禁（node --test）。
//
// 用户明示纪律（2026-11-30）：
//   ① 通用功能只写一份（不许多份实现）；
//   ② 通用功能**不要依赖太多文件** —— 工具之间不得直接互相引用全局，一律经 `v2util.dep()`。
//
// 为什么（真实代价，本会话已付过 4 次）：
//   - toast / banner / 错误映射 / 剪贴板 各被重复实现 2–16 份，改判据要改 N 处，漏一处就漂移；
//   - `copy.js` 曾直接引用 `window.v2toast` + `window.v2err`，`confirm.js` 引用
//     `window.v2err` + `window.v2focusTrap` ⇒ 加载顺序变成隐式契约，单个工具无法独立单测。
//
// 判据：
//   1. **L0 纯函数工具**（零依赖）：banner / inflight / latest / paging / poll-gate / error-text
//      不得引用任何 `window.v2*`（必须能被任意顺序加载、并能被 node 直接 require）；
//   2. **L1 组合工具**（toast / copy / confirm / focus-trap）不得直接引用其它工具的全局，
//      必须经 `v2util.dep(...)`；
//   3. 工具清单是**显式白名单**：新增工具文件必须登记（否则是"事实上的多份实现"温床）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const NL = String.fromCharCode(10);

/** L0：零依赖纯函数工具（必须能独立 require、任意加载顺序）。 */
const L0 = ['banner.js', 'inflight.js', 'latest.js', 'paging.js', 'poll-gate.js', 'error-text.js'];
/** L1：组合工具（允许经 v2util 取依赖）。 */
const L1 = ['toast.js', 'copy.js', 'confirm.js', 'focus-trap.js'];
/** 装配器与装配点。 */
const ASSEMBLY = ['util.js', 'shell.js'];

function read(name) {
  return fs.readFileSync(path.join(DIR, name), 'utf8');
}

/** 去掉注释（判据只看代码；注释里引用反面写法不算违规）。 */
function code(name) {
  var s = read(name).replace(/\/\*[\s\S]*?\*\//g, '');
  return s.split(NL).filter(function (l) { return l.trim().indexOf('//') !== 0; }).join(NL);
}

/** 收集 `window.v2Xxx` 引用。 */
function globalsIn(src) {
  var out = [];
  var re = /window\.(v2[A-Za-z]+)/g;
  var m;
  while ((m = re.exec(src)) !== null) { out.push(m[1]); }
  return out;
}

test('门禁自身有效：工具清单文件都存在', () => {
  L0.concat(L1, ASSEMBLY).forEach(function (n) {
    assert.ok(fs.existsSync(path.join(DIR, n)), '工具清单登记了不存在的文件：' + n);
  });
  assert.ok(L0.length + L1.length >= 9, '工具清单过小，可能被改窄');
});

test('L0 纯函数工具不得引用任何 window.v2*（零依赖）', () => {
  // error-text 自己导出 v2err 别名挂载，属自导出。
  var own = { 'error-text.js': 'v2err' };
  var bad = [];
  L0.forEach(function (n) {
    var src = code(n);
    globalsIn(src).forEach(function (g) {
      if (own[n] === g) { return; }
      bad.push(n + ': ' + g);
    });
    if (/\bdocument\s*\./.test(src)) { bad.push(n + ': document.*'); }
  });
  assert.deepStrictEqual(bad, [], 'L0 工具必须零依赖（纯函数）：' + NL + '  ' + bad.join(NL + '  '));
});

test('L1 组合工具不得直接引用其它工具的全局（必须经 v2util.dep）', () => {
  var own = { 'toast.js': 'v2toast', 'copy.js': 'v2copy', 'confirm.js': 'v2confirm', 'focus-trap.js': 'v2focusTrap' };
  var bad = [];
  L1.forEach(function (n) {
    globalsIn(code(n)).forEach(function (g) {
      if (g === own[n]) { return; }   // 自己的导出
      if (g === 'v2util') { return; } // 装配器
      bad.push(n + ': window.' + g);
    });
  });
  assert.deepStrictEqual(bad, [],
    'L1 工具必须经 v2util.dep("名字") 取依赖，不得直连其它工具全局：' + NL + '  ' + bad.join(NL + '  '));
});

test('工具层新增文件必须登记（防事实上的多份实现）', () => {
  var known = {};
  L0.concat(L1, ASSEMBLY).forEach(function (n) { known[n] = true; });
  var looksLikeTool = /^(util|error|banner|toast|copy|inflight|latest|poll|paging|focus|confirm)[a-z-]*\.js$/;
  var bad = [];
  fs.readdirSync(DIR).forEach(function (n) {
    if (n.indexOf('.test.js') >= 0) { return; }
    if (!n.endsWith('.js')) { return; }
    if (!looksLikeTool.test(n)) { return; }
    if (!known[n]) { bad.push(n); }
  });
  assert.deepStrictEqual(bad, [],
    '新增工具文件必须登记进本清单（否则会绕开依赖纪律）：' + NL + '  ' + bad.join(NL + '  '));
});

test('装配点存在：shell.js 必须调用 v2util.configure', () => {
  var src = code('shell.js');
  assert.match(src, /v2util\.configure\(/, 'shell.js 必须在 init 阶段装配工具层依赖');
  assert.match(src, /toast:\s*window\.v2toast/, '装配必须包含 toast');
  assert.match(src, /err:\s*window\.v2err/, '装配必须包含 err');
});

test('index.html 中 util.js 必须在所有工具之前加载', () => {
  var html = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');
  var tags = [];
  var re = /<script src="([^"]+)"><\/script>/g;
  var m;
  while ((m = re.exec(html)) !== null) { tags.push(m[1]); }
  var idxUtil = tags.indexOf('util.js');
  assert.ok(idxUtil >= 0, 'index.html 必须加载 util.js');
  L0.concat(L1).forEach(function (n) {
    var i = tags.indexOf(n);
    if (i < 0) { return; }
    assert.ok(idxUtil < i, 'util.js（#' + idxUtil + '）必须先于 ' + n + '（#' + i + '）');
  });
});
