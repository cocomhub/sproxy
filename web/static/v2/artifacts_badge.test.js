// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// artifacts_badge.test.js：产物已清理的任务，**列表行**也要说明（2026-12-11 实测缺口）。
//
// 缺陷：产物按保留策略清理后记录仍在、状态仍显示「已完成」——列表里看不出内容已没；服务端 plan
// 只剩「换链接重下」，但行上没有解释（提示只在详情里）。修法：行内加徽标，文案/提示复用
// `cloud-tasks.js` 的唯一来源（`ctArtifactsLabel` / `ctArtifactsTitle`）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const ct = read('../shared/cloud-tasks-format.js');
const tbl = read('cloud-table.js');

test('文案/提示只有一份来源，且必须挂在 window 上（classic script 顶层 const 不挂 window）', () => {
  assert.match(ct, /var ctArtifactsLabel = '产物已清理';/);
  assert.match(ct, /var ctArtifactsTitle = '产物已按保留策略清理/);
  // 详情徽标用同一来源
  assert.match(ct, /ctEsc\(ctArtifactsLabel\)/);
  assert.match(ct, /ctEsc\(ctArtifactsTitle\)/);
});

test('列表行有 artifactsBadge，并挂在状态列（与完整性/续传徽标同列）', () => {
  assert.match(tbl, /function artifactsBadge\(t\)/);
  assert.match(tbl, /if \(!t \|\| !t\.artifacts_removed\) \{ return null; \}/);
  // 文案优先取全局唯一来源，取不到才回落（回落的字面量与来源一致）
  assert.match(tbl, /window\.ctArtifactsLabel\) \|\| '产物已清理'/);
  assert.match(tbl, /span\.className = 'pill pill-warn';/);
  const seg = tbl.slice(tbl.indexOf('var ab = artifactsBadge(t);'));
  assert.match(seg.slice(0, 120), /stTd\.appendChild\(ab\)/, '必须追加到状态列');
});
