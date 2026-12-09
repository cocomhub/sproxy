// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// drawer_tabs_aria.test.js：文件详情抽屉的页签必须是**真正的 ARIA tabs**，且键盘可达。
//
// 缺陷（2026-12-10 真实浏览器实测）：`role="tablist"` 里的按钮只有 `aria-selected`，
// 没有 `role="tab"`、没有 `aria-controls`、面板也没有 `role="tabpanel"`；方向键完全无效
// ⇒ 读屏用户听不到「选项卡」，键盘用户只能靠 Tab 一个个过，且不知道当前页签控制哪个面板。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const js = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');

const TABS = ['info', 'meta', 'ver', 'share'];

test('每个页签都有 role=tab / aria-controls / id / roving tabindex', () => {
  for (const k of TABS) {
    const re = new RegExp(`<button[^>]*role="tab"[^>]*id="v2-drtab-${k}"[^>]*aria-controls="v2-drpane-${k}"`);
    assert.match(html, re, `页签 ${k} 缺少 role/id/aria-controls`);
    assert.match(html, new RegExp(`id="v2-drtab-${k}"[^>]*aria-selected="(true|false)"[^>]*tabindex="(-?1|0)"`),
      `页签 ${k} 缺少 aria-selected/tabindex`);
  }
});

test('每个面板都有 role=tabpanel + aria-labelledby + 可聚焦', () => {
  for (const k of TABS) {
    const re = new RegExp(`<div data-drpane="${k}"[^>]*role="tabpanel"[^>]*id="v2-drpane-${k}"[^>]*aria-labelledby="v2-drtab-${k}"[^>]*tabindex="0"`);
    assert.match(html, re, `面板 ${k} 缺少 tabpanel 语义`);
  }
});

test('showTab 维护 roving tabindex 并在键盘切换时搬焦点', () => {
  assert.match(js, /b\.setAttribute\('tabindex', on \? '0' : '-1'\)/, '必须维护 roving tabindex');
  assert.match(js, /if \(on && focusTab\) \{ b\.focus\(\); \}/, '键盘切换必须把焦点移到新页签');
});

test('页签支持 ←/→/Home/End（ARIA APG tabs 约定）', () => {
  assert.match(js, /ArrowRight/, '缺少 → 键');
  assert.match(js, /ArrowLeft/, '缺少 ← 键');
  assert.match(js, /'Home'/, '缺少 Home 键');
  assert.match(js, /'End'/, '缺少 End 键');
  // 键位表必须与 HTML 的四个页签一致（防止加了页签忘记键盘可达）。
  const keys = (js.match(/var TAB_KEYS = \[([^\]]+)\]/) || [])[1] || '';
  for (const k of TABS) { assert.ok(keys.includes(`'${k}'`), `TAB_KEYS 缺少 ${k}`); }
});
