// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chain_inflight.test.js：「链式下载」提交必须防连点（创建实体 + 每组真的开始下载）。
//
// 缺陷（2026-12-07，人工使用体验）：点「开始链式下载」到对话框关闭之间没有反馈 ⇒ 慢网络连点
// 会建出多个下载组，白占带宽与配额，还要逐个删。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'chain-download.js'), 'utf8');

test('提交按钮接 inflightGuard（带「创建中…」文案）', () => {
  // 2026-12-13 收敛：不再自定义包装（默认 label 移到**调用点**，那是业务策略不是能力适配）。
  assert.match(src, /var inflightGuard = \(typeof window !== 'undefined' && window\.v2dom\)/);
  assert.match(src, /inflightGuard\(k, submit, \{ label: '创建中…' \}\)/);
});

test('submit 必须返回 Promise（否则 guard 不会禁用按钮）', () => {
  assert.match(src, /return api\.json\('POST', '\/api\/cloud\/groups', \{/);
});
