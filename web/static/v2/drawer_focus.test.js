// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// drawer_focus.test.js：抽屉的焦点契约（WCAG 2.4.3）。
//
// 缺陷（2026-12-07，人工使用体验）：两个抽屉都是 role="dialog" + 遮罩（视觉上模态），
// 却没有焦点陷阱、也没有焦点归还 —— Tab 会走到遮罩背后的页面，关闭后焦点落回 body。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

for (const [file, openMarker, closeMarker] of [
  ['files-inspector.js', 'v2-dr-close', 'state.releaseTrap = window.v2focusTrap.trap(drawer);'],
  ['volume-drawer.js', 'v2-vd-close', 'state.releaseTrap = window.v2focusTrap.trap(d);'],
]) {
  const src = fs.readFileSync(path.join(__dirname, file), 'utf8');

  test(`${file}：打开时装焦点陷阱并把焦点移入抽屉`, () => {
    assert.ok(src.includes(closeMarker), '必须调用 v2focusTrap.trap');
    const idx = src.indexOf(closeMarker);
    const near = src.slice(Math.max(0, idx - 400), idx + 300);
    assert.ok(near.includes(`'${openMarker}'`), '必须把焦点放到关闭按钮（进入抽屉）');
    assert.ok(near.includes('.focus()'), '必须显式 focus（不是只装陷阱）');
  });

  test(`${file}：关闭时释放陷阱（焦点归还触发者）`, () => {
    assert.match(src, /if \(state\.releaseTrap\) \{ state\.releaseTrap\(\); state\.releaseTrap = null; \}/,
      '关闭路径必须 release，否则焦点不归还且背景滚动锁泄漏');
    assert.ok(src.includes('releaseTrap: null'), 'state 要声明释放句柄');
  });
}
