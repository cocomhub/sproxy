// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// confirm_text_plain.test.js：确认框/提示文案必须**纯文本** —— 它用 `textContent` 渲染，
// 文案里的 markdown 强调（`**…**`）会原样显示成星号。
//
// 缺陷（2026-12-07，人工使用体验）：两个最常出现的破坏性确认里带 `**覆盖**` / `**全部卷**`
// ⇒ 用户看到「将**覆盖**目标位置已存在的文件」，像未完成的模板。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const files = ['cloud-table.js', 'trash.js', 'i18n.js', 'confirm.js', 'banner.js'];

test('用户可见文案里不得出现 markdown 强调标记', () => {
  for (const f of files) {
    const src = fs.readFileSync(path.join(__dirname, f), 'utf8');
    const lines = src.split('\n');
    lines.forEach((line, i) => {
      const t = line.trim();
      if (t.startsWith('//') || t.startsWith('*') || t.startsWith('/*')) { return; } // 注释里的强调无妨
      assert.ok(!line.includes('**'), `${f}:${i + 1} 用户可见文案含 **（确认框是 textContent 渲染）: ${t}`);
    });
  }
});

test('破坏性确认文案仍是完整句子（去星号后语义不变）', () => {
  const table = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');
  assert.ok(table.includes("'将覆盖目标位置已存在的文件（无备份、不可撤销）'"));
  const trash = fs.readFileSync(path.join(__dirname, 'trash.js'), 'utf8');
  assert.ok(trash.includes("'将清空全部卷的回收站条目，此操作不可撤销。'"));
});
