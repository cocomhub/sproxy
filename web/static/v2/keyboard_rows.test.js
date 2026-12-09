// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// keyboard_rows.test.js：行导航（j/k/x）在焦点落到行内复选框时仍要工作，且起点跟随焦点。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'keyboard.js'), 'utf8');

test('isTyping 只把「文本录入」控件当输入（复选框/按钮类不让出快捷键）', () => {
  assert.match(src, /var nonText = \['checkbox', 'radio', 'button', 'submit', 'reset', 'file', 'range', 'color'\];/);
  assert.match(src, /return nonText\.indexOf\(type\) < 0;/);
  assert.match(src, /if \(tag === 'textarea' \|\| tag === 'select' \|\| t\.isContentEditable\) \{ return true; \}/);
});

test('moveRow 起点优先取焦点所在行', () => {
  assert.match(src, /var ae = document\.activeElement;/);
  assert.match(src, /if \(rows\[ai\] === ae \|\| rows\[ai\]\.contains\(ae\)\) \{ cur = ai; break; \}/);
});

test('Enter 在原生控件上让出（由控件自身处理）', () => {
  assert.match(src, /function isFormControl\(t\)/);
  assert.match(src, /if \(ev\.key === 'Enter' && !isFormControl\(ev\.target\) && focusedRow\(\)\)/);
});
