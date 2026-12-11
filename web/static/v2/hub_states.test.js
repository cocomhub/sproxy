// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// hub_states.test.js：Hub 分区「未启用 / 读取失败」不得被说成「没有节点」（2026-12-11 实测）。
//
// 修前：加载失败 → 横幅「Hub 未启用」（或错误原文）+ 空态「没有已注册节点 / Hub 未启用时此分区不可用」
// 同时出现 —— 两处在说同一件事，而且「没有节点」是**编造的结论**（真因可能只是读不到）。
// 另：RTT 同一含义（没有采样）有两种写法：「—」与「未采样」。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const src = read('mesh-console.js');
const html = read('index.html');

test('失败路径只留横幅：空态与统计必须隐藏', () => {
  const catchSeg = src.slice(src.indexOf("}).catch(function (e) {\n      renderHub([], {});"));
  assert.ok(catchSeg.length > 0, '找不到 loadHub 的 catch 分支');
  assert.match(catchSeg.slice(0, 700), /var empty = el\('v2-hub-empty'\);\s*\n\s*if \(empty\) \{ empty\.hidden = true; \}/);
  assert.match(catchSeg.slice(0, 700), /var stat = el\('v2-hub-stats'\);\s*\n\s*if \(stat\) \{ stat\.hidden = true; \}/);
});

test('「未启用」给可执行出路（配置项名称在文案里）', () => {
  assert.match(src, /'Hub 未启用（在配置里设 hub\.enabled: true 后重启）'/);
  // 404/501/503 才是「未启用」；其它（网络/5xx）必须说真失败，不能被说成未启用。
  assert.match(src, /st === 404 \|\| st === 501 \|\| st === 503/);
});

test('空态文案只在「已启用且无节点」语境下成立（不再写「Hub 未启用时不可用」）', () => {
  const seg = html.slice(html.indexOf('id="v2-hub-empty"'), html.indexOf('id="v2-hub-empty"') + 220);
  assert.ok(!/Hub 未启用时此分区不可用/.test(seg), '空态不得再复述「未启用」');
  assert.match(seg, /中继节点注册后会在此列出/);
});

test('RTT 同一含义只有一种写法（未采样），两种空值都走 rttLabel', () => {
  assert.match(src, /function rttLabel\(v\) \{/);
  assert.match(src, /if \(v == null \|\| v < 0\) \{ return '未采样'; \}/);
  assert.match(src, /rttLabel\(n\.rtt_ms\)/);
  assert.ok(!/n\.rtt_ms == null \? '—'/.test(src), '不得再出现「—/未采样」双写法');
});
