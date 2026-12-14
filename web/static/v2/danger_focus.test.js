// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// danger_focus.test.js：破坏性确认的默认焦点 + Enter 语义（防误删）。
//
// 缺陷（2026-12-07）：所有确认都聚焦「确定」，且 Enter 无条件 submit ⇒ 破坏性动作一次回车就执行。
// 修法：danger ⇒ 聚焦「取消」；Enter 只在焦点不在「取消」时才提交。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');

test('v2confirm：danger ⇒ 聚焦取消，普通 ⇒ 聚焦确定', () => {
  const src = read('confirm.js');
  assert.match(src, /if \(o\.danger\) \{ cancelBtn\.focus\(\); \} else \{ ok\.focus\(\); \}/,
    '破坏性确认必须聚焦「取消」');
});

test('v2confirm：Enter 必须尊重当前焦点（焦点在取消 ⇒ 取消）', () => {
  const src = read('confirm.js');
  assert.match(src, /if \(cancelEl && document\.activeElement === cancelEl\) \{ return; \}/,
    '焦点在「取消」时不得 submit（必须用 document.activeElement；`d` 未声明会抛 ReferenceError）');
});

test('openDialog：danger ⇒ 聚焦取消', () => {
  const src = read('files-actions.js');
  assert.match(src, /else if \(cfg\.danger\) \{ dlg\.cancel\.focus\(\); \}/, '输入对话框的确认路径同样适用');
});
