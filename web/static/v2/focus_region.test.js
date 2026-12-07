// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// focus_region.test.js：行内动作后焦点必须回到列表（辅助函数语义 + 接线）。
//
// 缺陷背景（2026-12-07，人工使用体验）：删除/重命名后列表整体重渲染，用户聚焦的按钮被销毁
// ⇒ 焦点落回 body，键盘用户要从头 Tab 一遍（连续删除尤其难受）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');

test('dom.focusRegion：给容器补 tabindex=-1 并聚焦', () => {
  const dom = require('./dom.js');
  const attrs = {};
  let focused = false;
  const node = {
    hasAttribute: (k) => Object.prototype.hasOwnProperty.call(attrs, k),
    setAttribute: (k, v) => { attrs[k] = v; },
    focus: () => { focused = true; }
  };
  dom.focusRegion(node);
  assert.equal(attrs['tabindex'], '-1', '容器必须可聚焦（tabindex=-1）');
  assert.ok(focused, '必须真的聚焦');
  // 空节点/无 focus：不得抛错（渲染路径上抛错会中断整次渲染）。
  assert.doesNotThrow(() => dom.focusRegion(null));
  assert.doesNotThrow(() => dom.focusRegion({}));
});

test('接线：动作成功后登记 refocus，渲染完把焦点放回列表', () => {
  const actions = read('files-actions.js');
  assert.match(actions, /if \(typeof view\(\)\.refocus === 'function'\) \{ view\(\)\.refocus\(\); \}/,
    'run() 成功分支必须登记重渲染后回焦');
  const view = read('files-view.js');
  assert.match(view, /refocus: false/, '必须有 refocus 状态位');
  assert.match(view, /d\.focusRegion\(body\.closest\('table'\) \|\| body\)/, '渲染完必须把焦点放回列表');
  assert.match(view, /refocus: function \(\) \{ state\.refocus = true; \}/, '必须暴露 refocus()');
});
