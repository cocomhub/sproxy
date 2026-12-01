// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// empty-guard.test.js：**失败不得显示「暂无数据」** 门禁（node --test）。
//
// 动机（2026-11-30 实测复现）：多个视图在请求失败时执行 `render([])`，而渲染函数末尾
// `empty.hidden = rows.length > 0` ⇒ 页面同时出现：
//
//	[!] 通知读取失败            ← 横幅
//	    暂无通知记录            ← 空态
//
// 两个互相矛盾的结论（失败 ≠ 没有记录）。用户看到「暂无记录」会以为已经清理干净，
// 实际只是没读到 —— 这比单纯报错更危险。
//
// 判据（结构级，不依赖运行）：若某文件在 **catch 块**里调用了渲染函数（常见的 `render([])`），
// 则该文件必须同时出现 `emptyGate(...).unknown()` 或对空态的显式隐藏（`empty.hidden = true`）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const NL = String.fromCharCode(10);

function sources() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))
    .map((n) => path.join(DIR, n));
}

function code(name) {
  const s = fs.readFileSync(name, 'utf8');
  return s.split(NL).filter((l) => !l.trim().startsWith('//')).join(NL);
}

/** 取所有 catch 块（按花括号配对）。 */
function catchBlocks(src) {
  const out = [];
  const lines = src.split(NL);
  for (let i = 0; i < lines.length; i++) {
    if (!/catch\s*\(\s*(function\s*\(|[\w$]+\s*=>)/.test(lines[i])) { continue; }
    let depth = 0;
    let started = false;
    const buf = [];
    for (let j = i; j < lines.length; j++) {
      buf.push(lines[j]);
      for (const ch of lines[j]) {
        if (ch === '{') { depth += 1; started = true; }
        else if (ch === '}') { depth -= 1; }
      }
      if (started && depth <= 0) { break; }
    }
    out.push(buf.join(NL));
  }
  return out;
}

test('门禁自身有效：能扫到 v2 源文件', () => {
  const n = sources().length;
  assert.ok(n >= 20, `应扫到 ≥20 个 v2 源文件，实际 ${n}`);
});

test('catch 里清空列表的视图必须同时隐藏空态（不得「失败 + 暂无数据」并存）', () => {
  const bad = [];
  for (const f of sources()) {
    const src = code(f);
    const blocks = catchBlocks(src);
    const clears = blocks.some((b) => /render\(\s*\[\s*\]\s*\)|renderRows\(\s*\[\s*\]\s*\)/.test(b));
    if (!clears) { continue; }
    const hides = /emptyGate\([^)]*\)\.unknown\(\)/.test(src)
      || /empty\.hidden\s*=\s*true/.test(src)
      || /v2dom\.emptyGate/.test(src);
    if (!hides) { bad.push(path.basename(f)); }
  }
  assert.deepStrictEqual(bad, [],
    '失败时清空列表必须同时隐藏空态（否则「读取失败」与「暂无数据」矛盾并存）：'
    + NL + '  ' + bad.join(NL + '  '));
});

test('判据能抓出违反形态（变异自检）', () => {
  const sample = [
    'function load() {',
    '  api.json("GET", "/x")',
    '    .catch(function (e) { render([]); banner("失败"); });',
    '}'
  ].join(NL);
  const blocks = catchBlocks(sample);
  assert.ok(blocks.some((b) => b.includes('render([])')), '夹具应被识别为「catch 里清空列表」');
  assert.ok(!/emptyGate\([^)]*\)\.unknown\(\)/.test(sample), '夹具应被判为违规（无隐藏空态）');
});
