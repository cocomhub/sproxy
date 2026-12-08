// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// format_usage.test.js：卷「已用」文案的唯一实现语义。
//
// 缺陷（2026-12-07，人工使用体验）：控制台概览卷表忽略 `usage_known`，没有用量来源的卷显示「0 B」
// （读作空卷）；卷面板同一数据写的是「未知」—— 同一数据两种呈现，其中一种是误导。

const assert = require('node:assert/strict');
const path = require('node:path');
const test = require('node:test');

const fmt = require(path.join(__dirname, 'format.js'));

test('usage_known=false ⇒ 未知（不是 0 B / 不是 0%）', () => {
  assert.equal(fmt.formatUsage(0, 1024, false), '未知');
  assert.equal(fmt.formatUsage(1024, 1024, false), '未知', '即使给了数字，未知来源也不得显示数字');
});

test('已知用量：大小 + 百分比；容量 0（不限）不显示百分比', () => {
  assert.equal(fmt.formatUsage(512, 1024, true), '512 B · 50%');
  assert.equal(fmt.formatUsage(512, 0, true), '512 B');
  assert.equal(fmt.formatUsage(0, 1024, true), '0 B · 0%', '真零用量仍应显示 0 B（与"未知"区分）');
});
