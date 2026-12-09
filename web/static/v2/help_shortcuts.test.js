// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// help_shortcuts.test.js：快捷键帮助必须由 SHORTCUTS（唯一来源）渲染，且覆盖真实实现的全部键位。
//
// 缺陷（2026-12-07，人工使用体验 / 可发现性）：帮助面板此前是 HTML 手写静态行，与 onKeyDown 长期漂移
// —— Alt+1..9、Alt+←/→、「/」、Ctrl+A、Delete 都实现了却没人知道。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const kb = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('HTML 不再手写快捷键行（必须由 JS 渲染）', () => {
  assert.match(html, /<div class="sheet-body" id="v2-help-body"><\/div>/);
  assert.ok(!html.includes('<span>j / k</span>'), '静态行必须删除（否则会与实现再次漂移）');
});

test('SHORTCUTS 覆盖 onKeyDown 实现的所有键位', () => {
  const need = ['⌘K / Ctrl+K', 'Alt+1', 'Alt+←', 'g f / t / r / c / s', '/', 'j / k', 'x', 'Enter', '⌘A / Ctrl+A', 'Delete', '?', 'Esc'];
  for (const k of need) {
    assert.ok(kb.includes(`keys: '${k}`), `SHORTCUTS 缺少 ${k}`);
  }
});

test('帮助行由 renderHelp 渲染（打开时），描述走 i18n', () => {
  assert.match(kb, /function renderHelp\(\)/);
  assert.match(kb, /var body = el\('v2-help-body'\);/);
  assert.match(kb, /window\.v2i18n\.t\(it\.desc\)/);
  assert.match(kb, /if \(show\) \{\s*\n\s*renderHelp\(\);/);
});

test('新增描述都在词典里（i18n 门禁）', () => {
  for (const k of ['直接跳转到第 N 个分区', '切换到上一个 / 下一个分区', '聚焦搜索框（文件页）', '全选当前已加载的文件（文件页）', '删除所选文件（需确认；文件页）']) {
    assert.ok(dict.includes(`"${k}":`), `缺词条：${k}`);
  }
});

test('g 序列覆盖全部顶层路由（新增路由必须同步 map 与帮助）', () => {
  // 顶层路由清单以 shell.js 的 ROUTES 为唯一来源。
  const shell = fs.readFileSync(path.join(__dirname, 'shell.js'), 'utf8');
  const routes = (shell.match(/var ROUTES = \[([^\]]+)\]/) || [])[1] || '';
  const names = routes.split(',').map((x) => x.trim().replace(/'/g, '')).filter(Boolean);
  const map = (kb.match(/var map = \{([^}]+)\}/) || [])[1] || '';
  for (const r of names) {
    assert.ok(new RegExp('\b' + r + ':').test(map) || map.includes("'" + r + "'"), `g 序列缺少顶层路由 ${r}`);
  }
  // 帮助描述也要列出全部路由（否则用户不知道有这个键位）。
  const desc = (kb.match(/keys: 'g f \/ t \/ r \/ c([^']*)'/) || [])[1] || '';
  assert.ok(desc.includes('s'), '快捷键帮助的 g 序列必须包含 s（系统）');
});
