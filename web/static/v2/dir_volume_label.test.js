// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// dir_volume_label.test.js：目录行的「卷」列不得显示「—」。
//
// 缺陷（2026-12-07，人工使用体验）：服务端目录条目不带 volume（聚合视图下是跨卷逻辑目录；
// 单卷视图下省略）⇒ 行里显示「—」，用户以为"卷未知/丢了"。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('目录且无 volume：单卷视图显示当前卷，聚合视图显示「跨卷」+说明', () => {
  assert.match(src, /\} else if \(file\.isDir\) \{/);
  assert.match(src, /ownPill\.textContent = state\.volume;/);
  assert.match(src, /volTd\.textContent = '跨卷';/);
  assert.match(src, /volTd\.title = '聚合视图下的逻辑目录：同名目录可能分布在多个卷';/);
});

test('两条文案在词典里（i18n 门禁）', () => {
  assert.ok(dict.includes('"跨卷":'));
  assert.ok(dict.includes('"聚合视图下的逻辑目录：同名目录可能分布在多个卷":'));
});
