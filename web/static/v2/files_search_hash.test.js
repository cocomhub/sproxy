// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// files_search_hash.test.js：文件页搜索词必须进 URL（2026-12-11 实测缺口）。
//
// 缺陷：文件页是**唯一**把搜索词只存在内存的列表 —— 刷新 / 复制链接 / 浏览器回退都会丢，
// 而任务表、事项表早已把 q/status/page 写进 hash。同一族功能两种行为，用户会以为搜索没生效。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');

test('解析：目录段必须**先剥掉** ?q=，否则查询串会污染子目录', () => {
  const fn = src.slice(src.indexOf('function subdirFromHash()'), src.indexOf('function queryFromHash()'));
  assert.match(fn, /\.split\('\?'\)\[0\]/, 'subdirFromHash 必须先剥 query');
  assert.match(src, /function queryFromHash\(\)/);
  assert.match(src, /function hashParam\(name\)/, 'hash 参数统一解析');
  assert.match(src, /new RegExp\('\(\?:\^\|&\)' \+ name \+ '=\(\[\^&\]\*\)'\)/, 'q/volume/preview 按参数边界解析');
});

test('构造：hashForSubdir 支持可选 q（无 q 时不带 ?）', () => {
  assert.match(src, /function hashForSubdir\(subdir, q, preview\)/);
  assert.match(src, /if \(state\.explicitVolume && state\.volume\)/);
  assert.match(src, /return params\.length \? h \+ '\?' \+ params\.join\('&'\) : h;/);
});

test('写入：搜索动作必须写 hash（replaceState，与任务表同口径）', () => {
  assert.match(src, /function syncSearchHash\(\)/);
  assert.match(src, /history\.replaceState\(null, '', hashForSubdir\(state\.subdir, state\.query\)\)/);
  const runSeg = src.slice(src.indexOf('function runSearch()'), src.indexOf('function runSearch()') + 400);
  assert.match(runSeg, /syncSearchHash\(\);/, 'runSearch 必须写 hash');
});

test('读取：load() 必须把 hash 里的 q 同步回状态与输入框', () => {
  assert.match(src, /function applyQueryFromHash\(\)/);
  assert.match(src, /if \(s && s\.value !== q\) \{ s\.value = q; \}/);
  const loadSeg = src.slice(src.indexOf('function load(reset)'), src.indexOf('var path = listPath();'));
  assert.match(loadSeg, /applyQueryFromHash\(\);/, 'load 必须先应用 hash 里的 q');
});
