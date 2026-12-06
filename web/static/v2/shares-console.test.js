// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 分享列表的「结果是否完整」提示（纯函数判据，2026-12-04）。
//
// 缺陷：`GET /api/shares` 此前整表返回、无分页无标注；服务端加上 `limit` 后，若 UI 不提示：
//   ① 用户会以为「列表只有这些」（更早的没列出来）；
//   ② 分区顶部的状态筛选是**客户端过滤**，只作用于已加载的条目 —— 不说明就会把
//      「筛选出 3 条」读成「一共只有 3 条」（与本仓「假全选」同类）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const m = require('./shares-console.js');

test('sharesNotice: 仅 truncated===true 时提示；其余空串', () => {
  const want = '仅显示最近一批分享链接（更早的未列出；筛选作用于已加载的条目）';
  assert.strictEqual(m.sharesNotice({ truncated: true }), want);
  assert.strictEqual(m.sharesNotice({ truncated: false }), '');
  assert.strictEqual(m.sharesNotice({}), '');
  assert.strictEqual(m.sharesNotice(null), '');
  assert.strictEqual(m.sharesNotice({ truncated: 'true' }), ''); // 弱类型不算
});

test('sharesNotice: 文案必须整句命中词典；load 必须真的调用它', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const notice = m.sharesNotice({ truncated: true });
  const i18nSrc = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
  assert.ok(i18nSrc.includes('"' + notice + '"'), '词条缺失: ' + notice);

  const src = fs.readFileSync(path.join(__dirname, 'shares-console.js'), 'utf8');
  assert.match(src, /var notice = sharesNotice\(body\)/, 'load 必须调用 sharesNotice');
  // 而且要**真的显示**：只算不用（`void notice`）同样骗人。
  assert.match(src, /if \(notice\) \{ banner\(/, 'load 必须把提示显示出来');
});
