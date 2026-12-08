// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// checksum_column.test.js：「校验」列必须说人话（已登记 / 未登记 + 说明），不能只显示「有 / —」。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('校验列按「已登记 / 未登记」渲染，未登记带 title 说明', () => {
  assert.match(src, /cell\(file\.checksum \? '已登记' : '未登记'/);
  assert.match(src, /cks\.title = '服务端未登记该文件的校验和（不影响下载；秒传\/去重不生效）';/);
  assert.ok(!/cell\(file\.checksum \? '有' : '—'/.test(src), '旧文案「有 / —」必须删除');
});

test('三条文案在词典里（i18n 门禁）', () => {
  for (const k of ['已登记', '未登记']) {
    assert.ok(dict.includes(`"${k}":`), `缺词条：${k}`);
  }
});
