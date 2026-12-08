// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// filter_announce.test.js：筛选/排序变更也要播报结果（分页指纹可能不变 ⇒ 不能只靠它）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('reload（筛选/排序/卷切换）置 pendingFilterAnnounce；renderPager 优先播报它', () => {
  assert.match(src, /var pendingFilterAnnounce = false;/);
  assert.match(src, /pendingFilterAnnounce = true;/);
  assert.match(src, /if \(pendingFilterAnnounce && pagerText\) \{/);
  assert.match(src, /announce\('筛选已应用：' \+ pagerText\);/);
  assert.match(src, /pendingFilterAnnounce = false;/);
});

test('文案在词典里（i18n 门禁）', () => {
  assert.ok(dict.includes('"筛选已应用：":'));
});
