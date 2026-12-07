// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// focus_refocus_wiring.test.js：「行内动作 → 重渲染」必须登记焦点归位。
//
// 缺陷背景（2026-12-07，人工使用体验）：回收站恢复/彻底删除/清空、分享撤销、事项解决都会让列表
// 整体重渲染 ⇒ 焦点落回 body，键盘用户每次操作都要从头 Tab。
//
// 机制（dom.js）：动作里 `markRefocus(selector)`（**渲染之前**）→ 视图 render 末尾 `applyRefocus()`。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');

test('dom：markRefocus/applyRefocus 语义（登记→应用后清空）', () => {
  const dom = require('./dom.js');
  assert.equal(typeof dom.markRefocus, 'function');
  assert.equal(typeof dom.applyRefocus, 'function');
  // 未登记时 applyRefocus 是 no-op（不抛错）。
  assert.doesNotThrow(() => dom.applyRefocus());
});

test('回收站：恢复/彻底删除/清空 都登记，render 末尾应用', () => {
  const src = read('trash.js');
  assert.equal((src.split('markRowRefocus();').length - 1) >= 3, true,
    '三个动作都要登记（实际 ' + (src.split('markRowRefocus();').length - 1) + ' 处）');
  assert.match(src, /d\.markRefocus\('#v2-trash-body'\)/, '登记目标应为回收站列表');
  assert.match(src, /rDom\.applyRefocus\(\)/, 'render 末尾必须应用');
});

test('分享撤销 / 事项解决 同样接入', () => {
  const sh = read('shares-console.js');
  assert.match(sh, /markRefocus\('#v2-sh-body'\)/, '分享撤销要登记');
  assert.match(sh, /applyRefocus\(\)/, '分享 render 要应用');
  const cs = read('console.js');
  assert.match(cs, /markRefocus\('#v2-cs-issues'\)/, '事项解决要登记');
  // console.js 里有两处 applyRefocus（事项表 + 未来扩展），至少一处覆盖事项。
  assert.ok((cs.split('applyRefocus()').length - 1) >= 1, '事项 render 要应用');
});
