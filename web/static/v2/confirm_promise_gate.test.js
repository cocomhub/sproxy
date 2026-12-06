// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// confirm_promise_gate.test.js —— 门禁：「确认框里发写请求」的回调必须返回 Promise。
//
// 契约（`confirm.js`）：`v2confirm` 只有见到 Promise 才保持对话框打开、把 Ok 改成「处理中…」
// 并阻止二次提交。不返回 ⇒ 框秒关，慢操作期间用户看不到任何进展，还会再点一次。
//
// 为什么要门禁（2026-12-05）：本会话已因此返工 **4 次**（批量删除 / 单条删除 / 清空回收站 /
// 删除模式）。靠记性必然出现第 5 次。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const DIR = __dirname;

/**
 * 白名单：确认回调里含写请求但**确实不需要** Promise 的场景。每条必须写理由。
 */
const ALLOW = {
  // 目前为空：所有写请求确认回调都已返回 Promise。
};

function sources() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js') && n !== 'confirm.js')
    .sort();
}

/** 取从某行起、到匹配的 `});` 为止的代码块（启发式：最多 40 行 / 括号深度归零）。 */
function blockFrom(lines, start) {
  let depth = 0;
  const out = [];
  for (let i = start; i < lines.length && i < start + 40; i++) {
    const line = lines[i];
    out.push(line);
    for (const ch of line) {
      if (ch === '(' || ch === '{') { depth += 1; }
      if (ch === ')' || ch === '}') { depth -= 1; }
    }
    if (i > start && depth <= 0) { break; }
  }
  return out.join('\n');
}

test('确认回调里发写请求必须返回 Promise（v2confirm 契约）', () => {
  const bad = [];
  for (const f of sources()) {
    const lines = fs.readFileSync(path.join(DIR, f), 'utf8').split('\n');
    for (let i = 0; i < lines.length; i++) {
      const l = lines[i];
      // 覆盖三类入口：直接 v2confirm、项目内的 confirmDanger 包装、以及**自定义包装**
      // （如 transfer.js 的 confirmDo —— 它此前丢弃返回值，导致下面三个调用点即使写了 onOk 也不生效）。
      if (l.indexOf('v2confirm(') === -1 && l.indexOf('confirmDanger(') === -1 &&
          l.indexOf('confirmDo(') === -1 && l.indexOf('confirmDestructive(') === -1) {
        continue;
      }
      const blk = blockFrom(lines, i);
      // 只关心「回调里发写请求」的场景（GET 读不需要防重复）。
      //
      // ★ 写请求的判据必须包含**间接调用**：`perform(...)`（cloud-table 的动作分发）与
      // `run(...)`（各视图的「发请求 + toast + reload」）内部才发 POST/DELETE ——
      // 只看 `api.json(...)` 会让「回调里调 perform 却不 return」这种形态全部逃逸
      // （2026-12-05 实测：confirmDestructive 的调用点就是这么漏的）。
      if (!/api\.json\(\s*'(POST|PUT|DELETE)'|perform\(|run\(/.test(blk)) { continue; }
      const key = f + ':' + (i + 1);
      if (Object.prototype.hasOwnProperty.call(ALLOW, key)) { continue; }
      // 允许三种返回形态：return api.json(...) / return run(...) / return commit()。
      // 允许的返回形态：直接把请求/动作/包装的 Promise 交回去（`perform` 是 cloud-table 的动作分发）。
      if (/return\s+(api\.json|run|perform|commit|window\.)/.test(blk)) { continue; }
      // 包装函数**定义行**（`function confirmDo(...)`）不是调用点，由下面那条专用断言守。
      if (/function\s+confirm\w*\s*\(/.test(l)) { continue; }
      bad.push(key + '  ' + l.trim().slice(0, 60));
    }
  }
  assert.deepStrictEqual(bad, [],
    '确认回调必须返回 Promise（否则对话框秒关、可重复提交）：\n  ' + bad.join('\n  '));
});

test('ALLOW 每一条都必须有理由', () => {
  for (const [k, v] of Object.entries(ALLOW)) {
    assert.ok(v && v.trim().length >= 4, `ALLOW["${k}"] 必须写明理由`);
  }
});

test('包装函数 confirmDo / confirmDestructive 必须把 v2confirm 的 Promise 返回出去', () => {
  // 说明（2026-12-05 实测）：对话框开/关由**回调的返回值**决定（confirm.js 见 Promise 才保持打开），
  // 因此 `confirmDo` 丢返回值本身不会让框秒关 —— 但它让调用方无法串联/等待，
  // 且是「返回值不重要」这一误解的源头（三处调用点因此都没 return）。仍要求返回。
  const src = fs.readFileSync(path.join(DIR, 'transfer.js'), 'utf8');
  assert.match(src, /return window\.v2confirm\(\{ title: title/,
    'confirmDo 必须 return v2confirm(...)：便于调用方串联（对话框开关由回调返回值决定）');
  const ct = fs.readFileSync(path.join(DIR, 'cloud-table.js'), 'utf8');
  assert.match(ct, /return window\.v2confirm\(\{ title: '确认覆盖写入？'/,
    'confirmDestructive 必须 return v2confirm(...)');
});
