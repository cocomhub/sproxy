// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// inflight_opts_gate.test.js：`inflightGuard` 的本地包装**不得吃掉 opts**。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：6 个视图各写了一份
//   function inflightGuard(btn, fn) { return window.v2inflight.guard(btn, fn); }
// 只有 2 个参数 —— 于是调用方传的 `{ label: '刷新中…' }` 被**静默丢弃**：
// 卷表行内「刷新」按钮在大卷重建期间只变灰、文案仍是「刷新」，用户以为没反应就继续点
// （每点一次触发一次全量重扫）。
//
// 约束：包装必须 `(btn, fn, opts)` 且把 opts 传下去；最好直接用唯一实现。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const DIR = __dirname;
const FILES = fs.readdirSync(DIR).filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'));

test('不存在 2 参的 inflightGuard 本地包装（会丢 opts）', () => {
  const bad = [];
  for (const f of FILES) {
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    if (/function inflightGuard\(btn, fn\)\s*\{/.test(src)) { bad.push(f); }
  }
  assert.deepEqual(bad, [], '这些文件里的 inflightGuard 只收 2 个参数，opts.label 会被丢掉');
});

test('视图不再自定义 inflightGuard（统一绑定 dom 的委托，opts 天然透传）', () => {
  const bad = [];
  for (const f of FILES) {
    // dom.js 是**容错委托的落点**（唯一实现仍然在 inflight.js）。
    if (f === 'dom.js') { continue; }
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    if (/function inflightGuard\(/.test(src)) { bad.push(f); }
  }
  assert.deepEqual(bad, [], '这些文件仍自定义 inflightGuard（应绑定 window.v2dom.inflightGuard）');
  // 委托本身必须三参透传 opts（`guard(btn, fn, opts)`），否则 label 仍会被丢掉。
  const dom = fs.readFileSync(path.join(DIR, 'dom.js'), 'utf8');
  assert.match(dom, /function inflightGuard\(btn, fn, opts\) \{/);
  assert.match(dom, /I\.guard\(btn, fn, opts\)/);
  // 视图侧绑定必须带 require 兜底（node 单测会 require 这些文件）。
  let binds = 0;
  for (const f of FILES) {
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    const n = (src.match(/var inflightGuard = \(typeof window !== 'undefined' && window\.v2dom\)/g) || []).length;
    binds += n;
  }
  assert.ok(binds >= 6, `应有 ≥6 个视图绑定 dom.inflightGuard，实际 ${binds}`);
});
