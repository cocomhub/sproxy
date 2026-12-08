// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// route_announce.test.js：SPA 分区切换必须向读屏播报（aria-live）。
//
// 缺陷（2026-12-07，人工使用体验 / 无障碍）：v2 切换分区只切面板，焦点与文档都不变 ⇒
// 读屏用户按导航后没有任何反馈。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const shell = fs.readFileSync(path.join(__dirname, 'shell.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

test('切换分区播报到 #v2-live（且首屏不播报）', () => {
  assert.match(shell, /var lastAnnouncedRoute = null;/);
  assert.match(shell, /if \(lastAnnouncedRoute !== null && lastAnnouncedRoute !== route\) \{/);
  assert.match(shell, /var live = el\('v2-live'\);/);
  assert.match(shell, /if \(live\) \{ live\.textContent = t\[0\]; \}/);
});

test('播报容器必须是 polite 的 status（不是 alert，避免打断）', () => {
  assert.match(html, /id="v2-live" role="status" aria-live="polite" aria-atomic="true"/);
});
