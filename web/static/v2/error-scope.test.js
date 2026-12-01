// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// error-scope.test.js 是「错误文案 helper 的形参作用域」门禁（node --test）。
//
// 动机（2026-11-30 实测踩到）：批量把 `'XX失败：' + e.message` 换成 `errText(e, 'XX')` 时，
// 有些 catch 的形参叫 `err` 而不是 `e`：
//
//	.catch(function (err) {
//	  box.textContent = errText(e, '版本加载');   // ← e 未定义 ⇒ ReferenceError
//	})
//
// 后果比 bug 更糟：**异常发生在 catch 内部** ⇒ 错误提示完全消失，页面停在「加载中…」，
// 用户与测试都只看到「没反应」。这类错不会被打包/语法检查发现（JS 允许未声明引用），
// 只有真正跑到那个分支才炸 —— 而失败分支恰恰是最少被跑到的路径。
//
// 判据：v2 源码里 `catch(function (X) {` 起的块（向下若干行）中，若调用了
// errText/errTech/errInfo/describeError，其实参必须是形参 `X` 本身（不能是 e/err 之类）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const V2_DIR = __dirname;
const HELPER_RE = /\b(errText|errTech|errInfo|describeError|classify|describe)\s*\(\s*([A-Za-z_$][\w$]*)/g;
const CATCH_RE = /catch\s*\(\s*function\s*\(\s*([A-Za-z_$][\w$]*)\s*\)/;
/**
 * 取从一个 `catch(function (X) {` 起的块文本（按花括号配对，不是固定行数窗口）。
 *
 * 固定行数窗口会把**相邻的另一个 catch** 也圈进来（实测误报：内层 `.catch(function (e)` 的
 * 调用被算到外层 `catch(function (err)` 上）⇒ 必须按括号配对精确切块。
 */
function catchBlock(lines, startIdx) {
  const out = [];
  let depth = 0;
  let started = false;
  for (let i = startIdx; i < lines.length; i++) {
    const line = lines[i];
    out.push(line);
    for (const ch of line) {
      if (ch === '{') { depth += 1; started = true; }
      else if (ch === '}') { depth -= 1; }
    }
    if (started && depth <= 0) { break; }
  }
  return out.join(String.fromCharCode(10));
}

function listSources() {
  return fs.readdirSync(V2_DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))
    .map((n) => path.join(V2_DIR, n));
}

test('门禁自身有效：能扫到 v2 源文件', () => {
  const files = listSources();
  // 下限保护：若目录被搬走/后缀改名，这里立刻红，而不是「0 个问题 = 通过」。
  assert.ok(files.length >= 20, `应扫到 ≥20 个 v2 源文件，实际 ${files.length}`);
});

test('catch 块内的错误文案 helper 必须使用该块自己的形参', () => {
  const bad = [];
  for (const file of listSources()) {
    const lines = fs.readFileSync(file, 'utf8').split('\n');
    for (let i = 0; i < lines.length; i++) {
      const m = CATCH_RE.exec(lines[i]);
      if (!m) { continue; }
      const param = m[1];
      const block = catchBlock(lines, i);
      HELPER_RE.lastIndex = 0;
      let h;
      while ((h = HELPER_RE.exec(block)) !== null) {
        const helper = h[1];
        const arg = h[2];
        // 只关心「看起来像错误对象」的实参：e / err / error。
        if (!/^(e|err|error)$/.test(arg)) { continue; }
        if (arg !== param) {
          bad.push(`${path.basename(file)}:${i + 1} catch(${param}) 内调 ${helper}(${arg})`);
        }
      }
    }
  }
  assert.deepStrictEqual(bad, [],
    '错误文案 helper 使用了 catch 之外的变量名（运行期 ReferenceError，错误提示会完全消失）：\n  '
    + bad.join('\n  '));
});

test('门禁能抓出人为构造的错配（变异自检）', () => {
  // 直接在内存里跑判定逻辑，确保判据本身不是空转。
  const src = [
    '  }).catch(function (err) {',
    "    box.textContent = errText(e, '版本加载');",
    '  });'
  ].join('\n');
  const lines = src.split('\n');
  const m = CATCH_RE.exec(lines[0]);
  assert.ok(m, '夹具应被 CATCH_RE 命中');
  const block = lines.join('\n');
  HELPER_RE.lastIndex = 0;
  const h = HELPER_RE.exec(block);
  assert.ok(h, '夹具应被 HELPER_RE 命中');
  assert.strictEqual(h[2], 'e');
  assert.notStrictEqual(h[2], m[1], '形参 err 与实参 e 不同 ⇒ 判据应报错');
});
