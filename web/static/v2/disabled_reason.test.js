// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// disabled_reason.test.js：批量按钮置灰必须带 title 说明原因（"我明明选了"）。
//
// 缺陷（2026-12-07，人工使用体验）：此前只 `btn.disabled = true`，用户勾了任务后按钮仍不可点、
// 也不知道为什么。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('两个批量按钮都通过 explain() 设禁用与原因', () => {
  assert.match(src, /var explain = function \(btn, enabled, whyEmpty, whyNoMatch\) \{/);
  assert.match(src, /btn\.title = sel\.length === 0 \? whyEmpty : whyNoMatch;/);
  assert.match(src, /explain\(el\('v2-cs-tasks-retry'\), canRetry,/);
  assert.match(src, /explain\(el\('v2-cs-tasks-cancel'\), canCancel,/);
  assert.match(src, /'先勾选任务（可跨页）'/);
});

test('可用时必须清掉 title（否则会留下过期解释）', () => {
  assert.match(src, /if \(enabled\) \{ btn\.removeAttribute\('title'\); return; \}/);
});

test('三条文案都在词典里（i18n 门禁）', () => {
  for (const k of ['先勾选任务（可跨页）', '所选任务里没有「失败 / 已取消」的', '所选任务里没有「排队中 / 进行中」的']) {
    assert.ok(dict.includes(`"${k}":`), `缺词条：${k}`);
  }
});
