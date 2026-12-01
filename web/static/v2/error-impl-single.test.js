// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// error-impl-single.test.js：错误文案映射必须**只有一个实现**（node --test）。
//
// 动机（2026-11-30 二次踩到）：把映射接入 15 个视图时，我在**每个文件**里注入了同名的
// 4 行局部 helper（`errText` / `errTech`）⇒ **16 份重复实现**。后果：
//   - 改判据（如「已中文化的消息直接展示」）要改 16 处，漏一处就是行为不一致；
//   - 局部 helper 与 IIFE 形参作用域耦合，直接导致 docs/feature-review/15 的 ReferenceError。
//
// 判据：
//   1. 只允许 `error-text.js` 提供实现（`function errText/errTech/errInfo/describeError`
//      不得出现在其它文件）；
//   2. 视图侧一律是**别名**（`var errText = ... window.v2err.text ...`）且必须带
//      `typeof window !== 'undefined'` 守卫（否则 node 侧 require 该文件时 ReferenceError）；
//   3. `index.html` 中 `error-text.js` 必须是最早加载的 v2 脚本之一（别名在求值期取）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const IMPL_RE = /function\s+(errText|errTech|errInfo|describeError)\s*\(/;
const ALIAS_RE = /var\s+(errText|errTech|errInfo|describeError)\s*=/;

function sources() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))
    .map((n) => path.join(DIR, n));
}

test('门禁自身有效：能扫到 v2 源文件', () => {
  const n = sources().length;
  assert.ok(n >= 20, `应扫到 ≥20 个 v2 源文件，实际 ${n}`);
});

test('错误映射实现只能出现在 error-text.js', () => {
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js') { continue; }
    const src = fs.readFileSync(f, 'utf8');
    if (IMPL_RE.test(src)) { bad.push(`${name}: 出现了 ${IMPL_RE.exec(src)[0]}`); }
  }
  assert.deepStrictEqual(bad, [],
    '错误映射必须单一实现（error-text.js），其它文件只能用别名：\n  ' + bad.join('\n  '));
});

test('视图侧的别名必须带 typeof window 守卫（否则 node 侧 require 会炸）', () => {
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js') { continue; }
    const lines = fs.readFileSync(f, 'utf8').split('\n');
    for (let i = 0; i < lines.length; i++) {
      if (!ALIAS_RE.test(lines[i])) { continue; }
      const line = lines[i];
      if (!line.includes("typeof window !== 'undefined'")) {
        bad.push(`${name}:${i + 1} ${line.trim().slice(0, 90)}`);
      }
    }
  }
  assert.deepStrictEqual(bad, [],
    '别名必须写成 `(typeof window !== \'undefined\' && window.v2err) ? …`：\n  ' + bad.join('\n  '));
});

test('index.html 中 error-text.js 必须先于其它 v2 视图脚本', () => {
  const html = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');
  const tags = [...html.matchAll(/<script src="([^"]+)"><\/script>/g)].map((m) => m[1]);
  const idxError = tags.indexOf('error-text.js');
  assert.ok(idxError >= 0, 'index.html 必须加载 error-text.js');
  // 首个 v2 业务脚本（非外部 shared/sclient/vendor）必须在其之后。
  const firstV2 = tags.findIndex((t) => t.endsWith('.js') && !t.startsWith('../'));
  assert.ok(idxError <= firstV2,
    `error-text.js（#${idxError}）必须先于首个 v2 视图脚本（#${firstV2} = ${tags[firstV2]}）`);
});
