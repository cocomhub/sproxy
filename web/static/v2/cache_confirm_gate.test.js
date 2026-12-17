// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_confirm_gate.test.js —— 缓存池分区（v2 页面）不得用原生 confirm。
//
// 背景（2026-12-07，人工使用体验）：`web/static/cache-pools.js` 是 v1 根级脚本，但**被 v2 的
// 「缓存池」分区加载**。它此前用 `window.confirm`（同步阻塞、无 danger 样式、无焦点陷阱、
// 多行文案挤在原生弹窗里），与 v2 的模态规范（`v2confirm`）不一致；「唯一副本强制丢弃」这种
// 高危动作尤其不该用原生确认。
//
// 判据：本文件只允许在 **confirmUI 的回落分支**（v1 无 v2confirm 时）出现 `window.confirm(`。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const FILE = path.join(__dirname, '..', 'shared', 'cache-pools.js');

test('cache-pools.js：只用 confirmUI，且优先 v2confirm', () => {
  const src = fs.readFileSync(FILE, 'utf8');
  assert.match(src, /function confirmUI\(opts(, run)?\) \{/, '必须有统一确认入口');
  assert.match(src, /if \(window\.v2confirm\) \{/, '优先 v2confirm（v2 页面）');
  // `window.confirm(` 只允许出现在 confirmUI 的回落分支里（一次）与注释中。
  const codeOnly = src.split('\n').filter((l) => !l.trim().startsWith('//') && !l.trim().startsWith('*'));
  const hits = codeOnly.filter((l) => l.indexOf('window.confirm(') !== -1);
  assert.equal(hits.length, 1, 'window.confirm 只允许作为 confirmUI 的回落：' + JSON.stringify(hits));
  // 该行必须是「v2confirm 缺失时的回落」：直接判断它就在 confirmUI 函数体内。
  const fnStart = src.indexOf('function confirmUI(opts');
  const fnEnd = src.indexOf('\n  }', fnStart);
  const fnBody = src.slice(fnStart, fnEnd);
  assert.ok(fnBody.indexOf('window.confirm(opts.message)') !== -1,
    'window.confirm 必须位于 confirmUI 的回落分支');
});

test('高危「唯一副本强制丢弃」必须二次危险确认并说明代价', () => {
  const src = fs.readFileSync(FILE, 'utf8');
  assert.match(src, /这是唯一副本，确认丢弃？/, '必须有独立标题');
  assert.match(src, /无法从缓存恢复/, '必须说明丢弃代价（不可恢复）');
  assert.match(src, /okText: '强制丢弃', danger: true/, '必须是 danger 样式');
});

test('删除后焦点回列表（markRefocus + applyRefocus 成对）', () => {
  const src = fs.readFileSync(FILE, 'utf8');
  assert.match(src, /markListRefocus\('#v2-cp-body'\)/, '删池后回池表');
  assert.match(src, /markListRefocus\('#v2-cp-e-body'\)/, '删条目后回条目表');
  const applies = src.split('applyListRefocus()').length - 1;
  assert.ok(applies >= 2, '池表与条目表的 render 末尾都要 apply（实际 ' + applies + ' 处）');
});

test('删除动作必须作为 run 交回 v2confirm（请求期间框保持打开 + Ok「处理中…」）', () => {
  const src = fs.readFileSync(FILE, 'utf8');
  // 断言调用形态：`confirmUI({...}, function () { ... })` —— 两个参数的形态出现两次（删条目 / 删池）。
  const twoArg = src.split('}, function () {').length - 1;
  assert.ok(twoArg >= 3, '删条目 / 强制丢弃 / 删池 三处都应把动作作为 run（实际 ' + twoArg + ' 处）');
  // 不允许把删除请求放在确认之后的 .then 里（那会先关框、期间无反馈）。
  assert.ok(src.indexOf("}).then(function (ok) {\n      if (!ok) { return undefined; }") === -1,
    '不得把删除请求放在 confirmUI(...).then 里 —— 应作为 run 回调传入');
});
