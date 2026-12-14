// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// overlay_route_away.test.js：单例浮层必须跟着路由关闭 + 不得引用未声明变量。
//
// 缺陷（2026-12-13 浏览器实测）：
//   ① 设置面板 / 命令面板 / 确认框打开后切路由，都**留在新页面上**（只有抽屉在上一批修了）；
//   ② `confirm.js` 里写的是 `d.activeElement`（`d` 未声明）⇒ 每次回车抛 ReferenceError，
//      带输入框的确认框（新建 Secret）**回车不提交**。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');

test('dom.onRouteAway 是唯一实现', () => {
  const dom = read('dom.js');
  assert.match(dom, /function onRouteAway\(fn\)/, '唯一实现');
  assert.match(dom, /onRouteAway: onRouteAway/, '必须导出');
});

test('四个单例浮层都接 onRouteAway', () => {
  const files = { 'files-inspector.js': 'dAway.onRouteAway(onRouteAway)', 'settings.js': 'dAway.onRouteAway(function', 'keyboard.js': 'dAway.onRouteAway(function', 'confirm.js': 'D.onRouteAway(function' };
  Object.keys(files).forEach((f) => {
    assert.ok(read(f).indexOf(files[f]) >= 0, f + ' 必须接 onRouteAway（否则切路由后浮层残留在新页面上）');
  });
});

test('confirm.js 不得使用未声明的 d（d.activeElement）', () => {
  const src = read('confirm.js');
  assert.ok(src.indexOf('d.activeElement') < 0, '`d` 未声明 ⇒ ReferenceError，回车失效');
  assert.match(src, /document\.activeElement === cancelEl/, '必须用 document.activeElement 判断焦点');
});

test('全仓：出现 d.activeElement 的文件必须有 d 声明', () => {
  const dir = __dirname;
  const bad = [];
  for (const f of fs.readdirSync(dir).filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))) {
    const src = fs.readFileSync(path.join(dir, f), 'utf8');
    if (src.indexOf('d.activeElement') < 0) { continue; }
    if (!/(var|let|const)\s+d\s*=|\(\s*d\s*[,)]/.test(src)) { bad.push(f); }
  }
  assert.deepEqual(bad, [], '这些文件用了 d.activeElement 但没有 d 声明');
});
