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

test('每个包装都把 opts 传给唯一实现', () => {
  let wrappers = 0;
  for (const f of FILES) {
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    const re = /function inflightGuard\(btn, fn(, opts)?\)\s*\{[\s\S]*?\n  \}/g;
    let m;
    while ((m = re.exec(src))) {
      wrappers++;
      assert.match(m[0], /v2inflight\.guard\(btn, fn, opts/, `${f} 的包装没有透传 opts`);
    }
  }
  assert.ok(wrappers >= 6, `应有至少 6 处包装（含 3 参的 console/files-inspector），实际 ${wrappers}`);
});
