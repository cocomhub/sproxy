// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// nav_focus.test.js：导航相关的两条键盘契约（2026-12-11 实测）。
//
// 1. 窄屏分区左栏是**抽屉**（`transform: translateX(-100%)`），而 transform 不影响 Tab 序列 ⇒
//    关闭状态下按 Tab 会走进 x≈-288 的不可见按钮，「焦点消失」。窄屏关闭态必须 `inert`；
//    桌面态左栏常驻可聚焦 ⇒ 必须移除 inert。
// 2. 单页应用切路由/分区只是切 `hidden` ⇒ 键盘用户按 `g c` / `Alt+N` 后焦点掉回 `<body>`，
//    下一次 Tab 从文档开头重来。必须在「焦点确实丢了」时把焦点交给新内容
//    （鼠标点导航时焦点在导航按钮上 ⇒ 不抢焦点）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const nav = read('console-nav.js');
const shell = read('shell.js');
const consoleSrc = read('console.js');

test('窄屏左栏关闭态 inert（transform 移出屏幕仍在 Tab 序列里）', () => {
  assert.match(nav, /function syncRailInert\(\)/);
  // 判定必须同时看「窄屏」与「是否打开」：桌面常驻可聚焦，窄屏打开可聚焦。
  assert.match(nav, /if \(isNarrow && !open\) \{ nav\.setAttribute\('inert', ''\); \}/);
  assert.match(nav, /else \{ nav\.removeAttribute\('inert'\); \}/);
  // 打开：解除 inert 必须在 `st.openDomain` 之后（它才是判定依据），且早于 focus。
  const openSeg = nav.slice(nav.indexOf('function openDrawer(domain)'), nav.indexOf('function closeDrawer('));
  const setIdx = openSeg.indexOf('st.openDomain = domain;');
  const inertIdx = openSeg.indexOf('syncRailInert();');
  const focusIdx = openSeg.indexOf('cur.focus();');
  assert.ok(setIdx > 0 && setIdx < inertIdx && inertIdx < focusIdx,
    'openDrawer 顺序必须是 st.openDomain → syncRailInert → focus');
  // 关闭：先释放陷阱（焦点已还给触发按钮）再 inert，且要在清空 openDomain 之后。
  const closeSeg = nav.slice(nav.indexOf('function closeDrawer('), nav.indexOf('function isOpen()'));
  assert.ok(closeSeg.indexOf('st.trap(); st.trap = null;') < closeSeg.indexOf("st.openDomain = null;"),
    'closeDrawer 必须先释放陷阱');
  assert.ok(closeSeg.indexOf("st.openDomain = null;") < closeSeg.indexOf('syncRailInert();'),
    'closeDrawer 必须在清空 openDomain 之后再 inert');
  // 首帧与跨断点都要重算。
  assert.ok((nav.match(/syncRailInert\(\)/g) || []).length >= 4, 'init/open/close/MQ 变化四处都要同步');
});

test('路由切换后焦点归位（只在焦点确实丢失时接管）', () => {
  assert.match(shell, /function restoreFocusOnRoute\(route\)/);
  assert.match(shell, /lastFocusRoute === null\) \{ lastFocusRoute = route; return; \}/, '首屏不抢焦点');
  assert.match(shell, /ae\.closest\('\[data-panel\]\[hidden\]'\)/, '必须识别「焦点落在已隐藏面板内」');
  assert.match(shell, /restoreFocusOnRoute\(route\);/, 'renderRoute 必须调用');
});

test('分区切换后焦点归位（含「焦点停在页面标题上」）且目标必须可见', () => {
  assert.match(consoleSrc, /function restorePaneFocus\(name, domain\)/);
  assert.match(consoleSrc, /var onTitle = !!ae && ae\.id === 'v2-title';/);
  // 目标不可见时不能硬 focus（跨域跳转时本域 panel 可能还没显示 ⇒ 焦点会掉到 body）。
  assert.match(consoleSrc, /if \(head && head\.getClientRects\(\)\.length\) \{ target = head; \}/);
  assert.match(consoleSrc, /else \{ target = el\('v2-title'\); \}/);
  assert.match(consoleSrc, /restorePaneFocus\(name, domain\);/, 'setPane 必须调用');
});
