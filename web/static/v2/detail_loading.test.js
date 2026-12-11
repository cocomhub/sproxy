// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// detail_loading.test.js：抽屉/详情面板的「点击即反馈」与「失败 ≠ 空」契约（2026-12-11 实测）。
//
// 缺陷：
//  1. 任务详情：`box.hidden = false` 要等响应回来才执行 —— 慢后端下点「详情」几秒内**毫无反应**；
//     失败时栅格仍显示**上一条任务**的字段（张冠李戴）。
//  2. 卷详情：失败分支调 `renderDetail({})` ⇒ 渲染「此卷暂无可调配置」+ 概览「容量 不限」，
//     与错误横幅同时出现（两处说不同的事，且后者是编造的）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const consoleSrc = read('console.js');
const vd = read('volume-drawer.js');

test('任务详情：点击即显示面板 + 「加载中…」，栅格先清空', () => {
  const seg = consoleSrc.slice(consoleSrc.indexOf('function showTaskDetail(t)'));
  const head = seg.slice(0, 900);
  // 必须在发请求之前就打开面板并给占位。
  const openIdx = head.indexOf('box.hidden = false;');
  const fetchIdx = head.indexOf("api.json('GET', '/api/cloud/tasks/'");
  assert.ok(openIdx > 0 && fetchIdx > 0 && openIdx < fetchIdx, '必须**先**打开面板再请求');
  assert.match(head, /pre\.textContent = '加载中…';/);
  assert.match(head, /if \(body\) \{ body\.hidden = true; body\.innerHTML = ''; \}/, '栅格必须先清空（否则显示上一条任务）');
});

test('任务详情：失败时清掉栅格，只留错误文本', () => {
  const seg = consoleSrc.slice(consoleSrc.indexOf('function showTaskDetail(t)'));
  const catchSeg = seg.slice(seg.indexOf('.catch(function (e)'));
  assert.match(catchSeg.slice(0, 300), /if \(body\) \{ body\.hidden = true; body\.innerHTML = ''; \}/);
  assert.match(catchSeg.slice(0, 300), /pre\.textContent = errText\(e, '读取'\)/);
});

test('卷详情：失败走 clearDetail（不渲染「暂无可调配置」）', () => {
  assert.match(vd, /function clearDetail\(\)/);
  assert.match(vd, /clearDetail\(\);\s*\n\s*banner\(errText\(e, '读取卷详情'\)/, 'catch 必须调 clearDetail');
  assert.ok(!/\.catch\(function \(e\) \{\s*\n\s*renderDetail\(\{\}\)/.test(vd), '失败分支不得再 renderDetail({})');
  const body = vd.slice(vd.indexOf('function clearDetail()'), vd.indexOf('function clearDetail()') + 700);
  assert.match(body, /var empty = el\('v2-vd-empty'\);\s*\n\s*if \(empty\) \{ empty\.hidden = true; \}/);
  assert.match(body, /var box = el\('v2-vd-sections'\);\s*\n\s*if \(box\) \{ box\.textContent = ''; \}/);
  assert.match(body, /var info = el\('v2-vd-info'\);\s*\n\s*if \(info\) \{ info\.textContent = ''; \}/, '概览 kv 也要清（不得留「容量 不限」）');
});
