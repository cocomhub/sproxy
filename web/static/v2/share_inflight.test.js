// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// share_inflight.test.js：「创建分享」必须防连点（创建实体 + 真实副作用）。
//
// 缺陷（2026-12-07，人工使用体验）：每次点击生成一条可访问链接；点到结果出现之间没有反馈 ⇒
// 慢网络连点会建出多条分享，用户只能逐条撤销。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');

test('创建分享按钮接 inflightGuard（带「创建中…」文案）', () => {
  assert.match(src, /inflightGuard\(el\('v2-share-create'\), createShare, \{ label: '创建中…' \}\)/);
});

test('inflightGuard 绑定唯一实现（opts 透传在 dom.js 的委托里）', () => {
  // 2026-12-13 收敛：视图不再自定义包装，统一绑定 `dom.inflightGuard`。
  assert.match(src, /var inflightGuard = \(typeof window !== 'undefined' && window\.v2dom\)/);
  const dom = fs.readFileSync(path.join(__dirname, 'dom.js'), 'utf8');
  assert.match(dom, /I\.guard\(btn, fn, opts\)/, 'dom 的委托必须三参透传 opts');
});

test('createShare 必须返回 Promise（否则 guard 不会禁用按钮）', () => {
  assert.match(src, /return api\.json\('POST', '\/api\/shares', \{/);
});
