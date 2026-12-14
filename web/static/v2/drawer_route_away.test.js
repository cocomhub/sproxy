// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// drawer_route_away.test.js：离开文件视图必须关闭详情抽屉。
//
// 缺陷（2026-12-13 浏览器实测）：在文件页打开「详情」后点左栏切到回收站/控制台 ——
// 抽屉仍然开着（遮罩盖住新页面），焦点还被放到它的关闭按钮上。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');

test('hashchange 时离开 files 视图要关闭抽屉', () => {
  assert.match(src, /function onRouteAway\(\)/, '必须有路由离开处理器');
  // 监听走唯一实现（`v2dom.onRouteAway`）——每处各自 addEventListener('hashchange')
  // 会让「算不算换了路由」的判定漂移（2026-12-13 收敛）。
  assert.match(src, /onRouteAway\(onRouteAway\)/, '必须经 v2dom.onRouteAway 注册');
  assert.match(src, /indexOf\('#\/files'\) === 0/, '文件视图内保留（子目录/搜索/排序）');
  assert.match(src, /close\(true\)/, '显式导航 ⇒ 直接关闭（不打断导航）');
});

test('未保存修改不能静默丢弃 + 焦点有兜底', () => {
  const seg = src.slice(src.indexOf('function onRouteAway'), src.indexOf('function onRouteAway') + 1100);
  assert.match(seg, /var lost = metaEdits\.dirty\(\)/, '读取未保存状态');
  assert.match(seg, /未保存的 Meta 修改已丢弃/, '必须告知（toast）');
  assert.match(seg, /dom\.focusRegion\(title\)/, '焦点兜底到页面标题（与壳层同一实现）');
});
