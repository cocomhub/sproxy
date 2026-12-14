// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// issues_filter_hash.test.js：事项页的搜索/状态筛选必须进 URL（与传输页、审计页同口径）。
//
// 缺陷（2026-12-13 实测）：只有传输页把筛选写进 URL，事项页刷新/后退/分享会丢掉筛选条件；
// 而两页都用「筛选无结果」空态并提示「清除搜索或筛选条件」，行为却不一致。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('paneHash 对 issues 带筛选参数', () => {
  assert.match(src, /if \(section === 'issues'\) \{ extra = issueParams\(\); \}/, 'paneHash 分支');
  assert.match(src, /function issueParams\(\)/, '参数生成');
});

test('筛选变化与清除筛选都同步 URL', () => {
  const i = src.indexOf('issues.q = iq.value.trim();');
  assert.ok(i > 0, '缺少搜索接线');
  assert.match(src.slice(i, i + 260), /syncIssueHash\(\)/, '搜索变化要同步');
  const j = src.indexOf('issues.status = ist.value;');
  assert.match(src.slice(j, j + 220), /syncIssueHash\(\)/, '状态变化要同步');
  const k = src.indexOf('function clearIssueFilters');
  assert.match(src.slice(k, k + 400), /syncIssueHash\(\)/, '清除筛选要同步（否则地址还带着旧参数）');
});

test('从深链进来要回填并规整 URL', () => {
  const i = src.indexOf("if (name === 'issues') {");
  const seg = src.slice(i, i + 320);
  assert.match(seg, /applyIssueParams\(params\)/, '回填控件');
  assert.match(seg, /if \(fromHash\) \{ syncIssueHash\(\); \}/, '规整（丢掉空参数/非法值）');
  const f = src.indexOf('function applyIssueParams');
  assert.match(src.slice(f, f + 420), /v2-cs-issues-q/, '回填搜索框');
  assert.match(src.slice(f, f + 420), /v2-cs-issues-status/, '回填状态下拉');
});
