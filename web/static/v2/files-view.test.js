// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// files-view.test.js —— 读面契约：聚合列表「部分卷读取失败」提示文案。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./files-view.js');

test('partialHintText：点名失败卷（去空/去重/保序）', () => {
  assert.strictEqual(
    m.partialHintText([' v2 ', '', 'v2', null, 'v3']),
    '部分卷读取失败，结果可能不完整：v2、v3（可稍后点「刷新」重试）'
  );
});

test('partialHintText：无卷名也给明确结论（不得静默）', () => {
  assert.strictEqual(
    m.partialHintText([]),
    '部分卷读取失败，结果可能不完整（可稍后点「刷新」重试）'
  );
  assert.strictEqual(
    m.partialHintText(undefined),
    '部分卷读取失败，结果可能不完整（可稍后点「刷新」重试）'
  );
});

test('调用点：列表响应带 partial 时必须提示（不得静默）', () => {
  // 纯函数用例保护不了调用点：把 load() 里的 `if (payload.partial) showPartial(...)` 删掉，
  // 文案函数照样绿 ⇒ 这里直接断言调用形态。
  const fs = require('node:fs');
  const path = require('node:path');
  const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
  assert.ok(src.indexOf('payload.partial') !== -1, 'load() 必须判断 payload.partial');
  assert.ok(src.indexOf('showPartial(') !== -1, 'load() 必须调用 showPartial(...)');
});

test('truncatedHintText：截断必须说清「没读完」（与 partial 区分）', () => {
  const t = m.truncatedHintText();
  assert.ok(t.indexOf('截断') !== -1, '文案必须点明截断: ' + t);
  assert.ok(t.indexOf('缩小关键词') !== -1, '文案必须给可执行建议: ' + t);
});

test('调用点：列表响应带 truncated 时必须提示', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
  assert.ok(src.indexOf('payload.truncated') !== -1, 'load() 必须判断 payload.truncated');
  assert.ok(src.indexOf('truncatedHintText()') !== -1, 'load() 必须调用 truncatedHintText()');
});
