// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// settings_dirty.test.js：设置面板的未保存选择，离开前必须提示；且复选框也要标脏。
//
// 缺陷（2026-12-07，人工使用体验）：`#v2-set-skip-confirm` 此前**没标脏** —— ① 迟到的 prefs 回填会把
// 用户刚勾的选项改回去；② 关闭面板时修改静默丢失。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'settings.js'), 'utf8');

test('close 在有未保存设置时要确认（danger ⇒ 默认焦点在取消）', () => {
  assert.match(src, /function close\(force\) \{/);
  assert.match(src, /if \(!force && prefsEdits\.dirty\(\) && window\.v2confirm\) \{/);
  assert.match(src, /title: '放弃未保存的设置修改？'/);
  assert.match(src, /okText: '放弃修改', danger: true/);
  assert.match(src, /prefsEdits\.reset\(\);\n        close\(true\);/, '确认后才关并清脏');
});

test('跳过二次确认复选框必须标脏（否则迟到回填会覆盖用户勾选）', () => {
  assert.match(src, /var skipCb = el\('v2-set-skip-confirm'\);\n    if \(skipCb\) \{ skipCb\.addEventListener\('change', function \(\) \{ prefsEdits\.mark\(\); \}\); \}/);
});

test('Esc：确认框开着时让给它', () => {
  assert.match(src, /if \(window\.v2confirm && window\.v2confirm\.isOpen && window\.v2confirm\.isOpen\(\)\) \{ return; \}/);
  assert.match(src, /if \(e\.key !== 'Escape' \|\| e\.defaultPrevented \|\| !box \|\| box\.hidden\) \{ return; \}/);
});

test('保存成功会清脏', () => {
  assert.match(src, /\.then\(function \(\) \{\n      prefsEdits\.reset\(\);/, '保存成功后必须 reset');
});
