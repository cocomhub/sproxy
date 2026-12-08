// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// confirm_multiline.test.js：多行确认文案的样式契约（`\n` 必须真的换行）。
//
// 缺陷（2026-12-07，人工使用体验）：破坏性确认与重命名确认用 `\n` 分段，但 `#v2-confirm-msg`
// 是普通 `<p>`（white-space: normal）⇒ 换行被折叠成空格，两段挤成一句。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');

test('确认文案容器保留换行（pre-line）', () => {
  assert.match(css, /#v2-confirm-msg \{ white-space: pre-line; \}/);
});

test('确实存在用 \n 分段的多行文案（否则这条样式没有意义）', () => {
  const table = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');
  assert.match(table, /'任务：' \+ \(\(task && \(task\.filename \|\| task\.id\)\) \|\| ''\)\]\.join\(String\.fromCharCode\(10\)\)/);
  const actions = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
  assert.match(actions, /T\('dlg\.rename\.current'\) \+ from \+ String\.fromCharCode\(10\)/, '重命名确认必须分两行（原名 / 说明）');
});
