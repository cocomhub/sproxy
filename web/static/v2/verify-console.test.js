// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 巡检报告的**「跳过」与「全一致」必须可区分**（纯函数判据，2026-12-04）。
//
// 缺陷：服务端 busy 时返回 `{concurrent: true, total: 0, ok: 0, mismatched: [], …}` ——
// 与「真的巡检完、0 个核对项、全部一致」**数据同形**。旧渲染照常画 KPI
// （核对项 0 / 一致 0 / 不符 0 / 缺失 0），用户看到的是「巡检通过」，而本次根本没跑。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const vf = require('./verify-console.js');

test('isSkippedReport: 只认布尔 concurrent===true', () => {
  assert.strictEqual(vf.isSkippedReport({ concurrent: true }), true);
  assert.strictEqual(vf.isSkippedReport({ concurrent: false, total: 3 }), false);
  assert.strictEqual(vf.isSkippedReport({ total: 0, ok: 0, mismatched: [] }), false); // 真·空结果 ≠ 跳过
  assert.strictEqual(vf.isSkippedReport({ concurrent: 'true' }), false); // 弱类型不算
  assert.strictEqual(vf.isSkippedReport(null), false);
});

test('normalizeReport: concurrent 透传；列表恒为数组', () => {
  const rep = vf.normalizeReport({ concurrent: true });
  assert.strictEqual(rep.concurrent, true);
  assert.deepStrictEqual(rep.mismatched, []);
  assert.deepStrictEqual(rep.missing, []);
  assert.deepStrictEqual(rep.errors, []);
});

test('渲染策略：跳过时必须隐藏 KPI（源码断言防止「算了不用」）', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const src = fs.readFileSync(path.join(__dirname, 'verify-console.js'), 'utf8');
  assert.match(src, /if \(isSkippedReport\(rep\)\) \{/, 'render 必须用 isSkippedReport 分支');
  assert.match(src, /kpis\.hidden = true;/, '跳过时必须隐藏 KPI 网格');
  assert.match(src, /kpis\.hidden = false;/, '正常路径必须恢复显示');
});
