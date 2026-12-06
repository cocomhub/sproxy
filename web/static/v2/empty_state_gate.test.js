// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// empty_state_gate.test.js —— 门禁：「列表加载失败 ⇒ 必须隐藏空态」。
//
// 契约（`dom.emptyGate`）：只有**成功装载且为 0 条**才显示「暂无 X」；结果未知（失败/被取代）必须
// `unknown()` 隐藏。否则页面同时出现「加载失败」与「暂无数据」两个矛盾结论（用户以为数据没了）。
//
// 为什么要门禁（2026-12-05）：该契约逐个视图手工遵守，transfer 页的**任务表与同步任务**两处漏了
// （任务组/冲突早修过，同文件同问题不同分支）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const DIR = __dirname;

/** 白名单：错误分支确实不需要隐藏空态的场景（动作失败，列表内容没变）。每条须写理由。 */
const ALLOW = {
  'audit-console.js|导出': '导出动作失败（列表内容未变，空态无需变动）',
  'notify-console.js|渠道自检': '自检动作失败（不是列表加载）',
  'shares-console.js|撤销': '撤销动作失败（列表内容未变）',
  'trash.js|恢复': '单条恢复动作失败（列表内容未变）',
  'trash.js|彻底删除': '单条删除动作失败（列表内容未变）',
  'trash.js|清空': '清空动作失败（列表内容未变）',
  'volumes-console.js|刷新': '刷新动作失败（列表内容未变）',
  'volumes-console.js|删除卷': '删除动作失败（列表内容未变）',
};

function sources() {
  return fs.readdirSync(DIR).filter((n) => n.endsWith('.js') && !n.endsWith('.test.js')).sort();
}

/** 取包含该行的最近函数体（向上找 `function xxx(`，最多 60 行）。 */
function enclosingFunction(lines, idx) {
  let start = idx;
  while (start > 0 && start > idx - 60 && lines[start].indexOf('function ') === -1) {
    start -= 1;
  }
  const m = /function\s+(\w+)/.exec(lines[start] || '');
  return { name: m ? m[1] : '?', body: lines.slice(start, idx + 10).join('\n') };
}

test('列表加载失败必须隐藏空态（emptyGate(...).unknown()）', () => {
  const bad = [];
  for (const f of sources()) {
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    const emptyIds = [...src.matchAll(/emptyGate\('([^']+)'\)/g)].map((m) => m[1]);
    if (!emptyIds.length) { continue; }   // 该文件不管空态
    const lines = src.split('\n');
    for (let i = 0; i < lines.length; i++) {
      if (lines[i].indexOf('.catch(') === -1) { continue; }
      const blk = lines.slice(i, i + 8).join('\n');
      // 只关心「把列表状态设为 error」的分支（动作失败不会走这里）。
      if (!/set\w*State\('error'|setState\('error'/.test(blk)) { continue; }
      if (blk.indexOf('unknown()') !== -1) { continue; }
      const fn = enclosingFunction(lines, i);
      const key = f + '|' + fn.name;
      if (Object.prototype.hasOwnProperty.call(ALLOW, key)) { continue; }
      bad.push(`${f}:${i + 1} fn=${fn.name}（见到 emptyGate 但错误分支未 unknown()）`);
    }
  }
  assert.deepStrictEqual(bad, [],
    '列表加载失败必须同时隐藏空态（否则「加载失败」+「暂无数据」并存）：\n  ' + bad.join('\n  '));
});

test('ALLOW 每一条都必须有理由', () => {
  for (const [k, v] of Object.entries(ALLOW)) {
    assert.ok(v && v.trim().length >= 4, `ALLOW["${k}"] 必须写明理由`);
  }
});
