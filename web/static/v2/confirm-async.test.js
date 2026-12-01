// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// confirm-async.test.js：确认框里发写请求必须用**回调形态**（node --test 门禁）。
//
// 动机（2026-11-30，已在本仓实际发生两次）：`v2confirm.input({...}).then(v => 发请求)` 这种
// **Promise 形态**会在点确定的瞬间 resolve 并关框，于是失败看不见、用户再点一次 ⇒ 重复提交。
// 而**回调形态** `v2confirm.open(opts, fn)` 能让对话框在 `fn` 返回 Promise 期间保持打开、
// 按钮禁用、失败原因显示在框内（见 docs/feature-review/19）。
//
// 判据（不看块里有没有 `api.json`，看**结构形态**）：
//   出现 `v2confirm.(input|open)(` ⇒ 找到同语句里的 `}).then(`；
//   若两者之间**没有**回调参数（`}, function` / `}, fn`）⇒ 违规。
//   只靠「块内是否有写请求」会漏报：调用点常把请求封装成 `runAction(...)`（实测漏报）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const NL = String.fromCharCode(10);
const CALL_RE = /v2confirm\.(input|open)\s*\(/;
const PROMISE_TAIL_RE = /\}\)\s*\.then\s*\(/;
/** 回调形态的标志：对象字面量之后紧跟回调参数。 */
const CALLBACK_MARK_RE = /\},\s*(function|\w+\s*=>|\w+\s*\{)/;

function sources() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js') && n !== 'confirm.js')
    .map((n) => path.join(DIR, n));
}

test('门禁自身有效：能扫到 v2 源文件', () => {
  const n = sources().length;
  assert.ok(n >= 20, `应扫到 ≥20 个 v2 源文件，实际 ${n}`);
});

test('确认框必须用回调形态（Promise 形态会先关框 ⇒ 失败不可见 + 重复提交）', () => {
  const bad = [];
  for (const f of sources()) {
    const lines = fs.readFileSync(f, 'utf8').split(NL);
    for (let i = 0; i < lines.length; i++) {
      const raw = lines[i].trim();
      if (raw.startsWith('//') || raw.startsWith('*') || raw.startsWith('/*')) { continue; }
      if (!CALL_RE.test(lines[i])) { continue; }
      const block = lines.slice(i, i + 60).join(NL);
      const tail = PROMISE_TAIL_RE.exec(block);
      if (!tail) { continue; }
      const head = block.slice(0, tail.index);
      if (CALLBACK_MARK_RE.test(head)) { continue; }
      bad.push(path.basename(f) + ':' + (i + 1));
    }
  }
  assert.deepStrictEqual(bad, [],
    '确认框必须用回调形态 v2confirm.open(opts, fn)（Promise 形态会先关框：失败不可见、'
    + '用户重复提交，见 docs/feature-review/19）：' + NL + '  ' + bad.join(NL + '  '));
});

test('判据能抓出 Promise 形态（变异自检）', () => {
  const promiseForm = [
    "      window.v2confirm.input({",
    "        title: 'x'",
    "      }).then(function (v) {",
    "        doWrite(v);",
    "      });"
  ].join(NL);
  const tail = PROMISE_TAIL_RE.exec(promiseForm);
  assert.ok(tail, '夹具应命中 PROMISE_TAIL_RE');
  assert.ok(!CALLBACK_MARK_RE.test(promiseForm.slice(0, tail.index)),
    'Promise 形态应被判为违规（无回调参数）');

  const callbackForm = [
    "      window.v2confirm.open({",
    "        title: 'x'",
    "      }, function (v) {",
    "        return doWrite(v);",
    "      });"
  ].join(NL);
  assert.ok(!PROMISE_TAIL_RE.test(callbackForm), '回调形态不应命中 .then 链判定');
});
