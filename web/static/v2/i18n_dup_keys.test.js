// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// i18n_dup_keys.test.js：词典里同一键只能出现一次（棘轮：只减不增）。
//
// 为什么（2026-12-13）：`web/static/v2/i18n.js` 的 ZH2EN 表里有 30 个重复键
// （`时间` / `路径` / `状态` / `批量重试` …）——JS 对象字面量**后者覆盖前者**，
// 若两处译文不同就会静默取后者（「同一语义两套实现」的隐形形态）。
// 本批先不批量清理（30 处需要逐条核对语义），改为**棘轮**：基线 30，新增即红。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
const BASE_DUPS = 28; // 2026-12-13 实测基线（只减不增；已从 30 降到 28）

test('词典不得新增重复键（棘轮）', () => {
  const seen = Object.create(null);
  const dups = [];
  const re = /^\s*"([^"]+)":/gm;
  let m;
  while ((m = re.exec(src)) !== null) {
    const k = m[1];
    seen[k] = (seen[k] || 0) + 1;
    if (seen[k] === 2) { dups.push(k); }
  }
  assert.ok(dups.length <= BASE_DUPS,
    `重复键从 ${BASE_DUPS} 增加到 ${dups.length}（后者覆盖前者 ⇒ 静默取错译文）：${dups.slice(0, 8).join(', ')}`);
});
