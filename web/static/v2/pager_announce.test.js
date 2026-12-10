// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// pager_announce.test.js：翻页必须向读屏播报分页文案（页面整块替换但焦点/文档不变）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

test('翻页时把 pagingText 写入 #v2-live（首屏不播）', () => {
  // 播报出口已收敛到 `v2dom.announce`（console.js 只做别名，缺失时退回直写）。
  assert.match(src, /function announce\(text\)[\s\S]{0,240}window\.v2dom/, 'console 的 announce 必须委托 v2dom.announce');
  assert.match(src, /var lastTaskPagerKey = null;/);
  // 翻页播报（筛选/排序另有 pendingFilterAnnounce 分支，见 filter_announce.test.js）。
  assert.match(src, /\} else if \(lastTaskPagerKey !== null && key !== lastTaskPagerKey && pagerText\) \{/);
});

test('播报容器是 polite 的 status（不打断读屏）', () => {
  assert.match(html, /id="v2-live" role="status" aria-live="polite" aria-atomic="true"/);
});
