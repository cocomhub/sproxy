// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// csv_wiring_gate.test.js —— 门禁：导出的字段转义必须走 `shared/csv.js`（唯一实现）。
//
// 为什么（2026-12-05）：仓里原有**三份**导出实现，各漏了不同的东西：
//   · `web/static/issues.js`（v1）：有条件加引号，**不防公式注入**；
//   · `v2/console.js#exportIssues`：总是加引号，**不防公式注入**；
//   · `v2/console.js#exportTasks`：**完全没转义**（文件名含 TAB/换行 ⇒ 整表错列/错行）。
// 单测只能守住 `shared/csv.js` 自身的语义；**有没有被用上**必须靠本门禁（否则回退成裸插也不会红）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const V2 = path.join(__dirname);
const WEB = path.join(__dirname, '..');

const read = (p) => fs.readFileSync(p, 'utf8');

test('v2 事项导出（CSV）走 sharedCsv.row', () => {
  const src = read(path.join(V2, 'console.js'));
  assert.match(src, /var csv = window\.sharedCsv;/, '必须取 sharedCsv');
  assert.match(src, /var rows = \[csv\.row\(head\)\];/, '表头用 csv.row');
  assert.match(src, /csv\.row\(\[it\.id, it\.kind/, '每行用 csv.row（不再手写引号转义）');
  // 旧的手写转义必须已移除（否则两条实现并存）。
  assert.ok(src.indexOf("var esc = function (v) { return '\"' + String(v == null") === -1,
    '不得保留手写 CSV 转义（← 会在公式注入时漏防）');
});

test('v2 任务导出（TSV）逐字段 tsvCell', () => {
  const src = read(path.join(V2, 'console.js'));
  assert.match(src, /var tsv = window\.sharedCsv;/, '必须取 sharedCsv');
  // 用**子串计数**而不是正则：源码里 join 的参数是真实的 TAB 字符，正则写 \\t 匹配不到
  // （首版就在这里误报）。
  const hits = src.split('.map(tsv.tsvCell)').length - 1;
  assert.equal(hits, 2, '表头与每行都必须逐字段转义（实际 ' + hits + ' 处）');
});

test('v1 事项导出（CSV）走 sharedCsv.cell', () => {
  const src = read(path.join(WEB, 'issues.js'));
  assert.match(src, /window\.sharedCsv\.cell\(v\)/, '优先委托 sharedCsv');
  // 回退分支也必须做公式防护（否则加载顺序异常时又裸插）。
  assert.match(src, /first === '=' \|\| first === '\+'/, '回退分支必须有公式触发字符检查');
});

test('两个页面都必须加载 shared/csv.js（否则导出按钮点了没反应）', () => {
  assert.match(read(path.join(V2, 'index.html')), /<script src="\.\.\/shared\/csv\.js"><\/script>/, 'v2 页面');
  assert.match(read(path.join(WEB, 'index.html')), /<script src="shared\/csv\.js"><\/script>/, 'v1 页面');
});
