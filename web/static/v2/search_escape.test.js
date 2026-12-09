// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// search_escape.test.js：搜索框 Esc = 清空（有内容）/ 失焦（已空），两个搜索框同一口径。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const files = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const console_ = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('文件页：Esc 清空并重载；已空则失焦；不冒泡给全局 Esc', () => {
  assert.match(files, /if \(e\.key === 'Escape'\) \{\s*\n\s*e\.preventDefault\(\);\s*\n\s*e\.stopPropagation\(\);/);
  assert.match(files, /if \(search\.value\) \{\s*\n\s*search\.value = '';\s*\n\s*runSearch\(\);\s*\n\s*\} else \{\s*\n\s*search\.blur\(\);/);
});

test('控制台任务搜索：同一口径（清空 + 重取 + 播报筛选已应用）', () => {
  assert.match(console_, /tq\.addEventListener\('keydown', function \(e\) \{/);
  assert.match(console_, /if \(!tq\.value\) \{ tq\.blur\(\); return; \}/);
  assert.match(console_, /tq\.value = '';\s*\n\s*tasks\.q = '';\s*\n\s*tasks\.page = 1;\s*\n\s*pendingFilterAnnounce = true;/);
});
