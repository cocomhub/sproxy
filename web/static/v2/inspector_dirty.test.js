// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// inspector_dirty.test.js：文件检查器「未保存的 Meta 修改」离开前必须提示。
//
// 缺陷（2026-12-07，人工使用体验）：`metaEdits` 此前只用于防止异步回填覆盖输入，
// 没有用于「关闭前提示」⇒ 改完没保存就 Esc/点关闭，修改静默丢失。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');

test('close 在有未保存 Meta 修改时要确认（danger ⇒ 默认焦点在取消）', () => {
  assert.match(src, /function close\(force\) \{/, 'close 必须支持强制关闭');
  assert.match(src, /if \(!force && metaEdits\.dirty\(\) && window\.v2confirm\) \{/, '必须检查未保存状态');
  assert.match(src, /title: '放弃未保存的 Meta 修改？'/, '文案要说明会丢失');
  assert.match(src, /okText: '放弃修改', danger: true/, '必须是危险确认');
  assert.match(src, /metaEdits\.reset\(\);\n        close\(true\);/, '确认后才关并清脏');
});

test('Esc：确认框开着时让给它（不让一次按键关两层）', () => {
  assert.match(src, /if \(window\.v2confirm && window\.v2confirm\.isOpen && window\.v2confirm\.isOpen\(\)\) \{ return; \}/,
    'Esc 必须避让已打开的确认框');
});

test('保存成功会清脏（否则保存后关闭仍被拦）', () => {
  assert.match(src, /metaEdits\.reset\(\);\n      state\.metaPrefilled = false;/, '保存成功后必须 reset');
});
