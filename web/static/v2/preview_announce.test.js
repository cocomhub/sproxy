// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// preview_announce.test.js：预览按 ←/→ 切换文件必须播报「第 i / n 个：文件名」。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'preview.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('step 切换后播报位置与文件名（只算非目录文件）', () => {
  assert.match(src, /function announcePos\(\)/);
  assert.match(src, /var files = \(list \|\| \[\]\)\.filter\(function \(x\) \{ return x && !x\.isDir; \}\);/);
  assert.match(src, /var tpl = '第 \{\{i\}\} \/ \{\{n\}\} 个：\{\{name\}\}';/);
  // 播报出口统一走 v2dom.announce（缺省退回直写 live 区域）。
  assert.match(src, /var txt = \(I && I\.tp\) \? I\.tp\(tpl, \{ i: idx \+ 1, n: files\.length, name: state\.name \}\) : tpl;/);
  assert.match(src, /d\.announce\(txt\)/);
  assert.match(src, /open\(name\);\s*\n\s*announcePos\(\);/);
});

test('文案在词典里（i18n 门禁）', () => {
  assert.ok(dict.includes('"第 {{i}} / {{n}} 个：{{name}}":'));
});
