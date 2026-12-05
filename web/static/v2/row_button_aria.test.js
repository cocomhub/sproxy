// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// row_button_aria.test.js 锁定「表格行内动作按钮必须带可辨识名称」。
//
// 缺陷（2026-12-05 扫描）：卷/回收站/版本/规则表每行都有「详情 / 删除 / 恢复」，
// 但这些按钮只有文本、没有 aria-label ⇒ 读屏用户遍历表格时听到一串同名按钮，
// 不知道操作的是哪一行（WCAG 1.3.1 / 2.4.4）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');

test('卷表 / 用户卷表 / secret 表的动作按钮带对象名', () => {
  const src = read('volumes-console.js');
  const count = (needle) => src.split(needle).length - 1;
  // 两张卷表各一个「详情」⇒ 必须**两处都有**（只断言 includes 会被「另一处仍在」骗过）。
  assert.equal(count("setAttribute('aria-label', '详情 ' + v.name)"), 2, '两张卷表的「详情」都要带卷名');
  assert.equal(count("setAttribute('aria-label', '删除 ' + v.name)"), 1, '用户卷的「删除」要带卷名');
  assert.equal(count("setAttribute('aria-label', '删除 ' + name)"), 1, 'secret 的「删除」要带名称');
});

test('回收站 / 版本历史 / 规则表的动作按钮带可辨识名称', () => {
  assert.match(read('trash.js'), /setAttribute\('aria-label', '恢复 ' \+ e\.rel\)/, '回收站恢复');
  const insp = read('files-inspector.js');
  assert.match(insp, /setAttribute\('aria-label', '恢复版本 v' \+ id\)/, '版本恢复');
  assert.match(insp, /setAttribute\('aria-label', '删除版本 v' \+ id\)/, '版本删除');
  // 规则表用**行内容**（path_regex）而不是「第 N 条」——中英语序不同，序数拼接没法翻译。
  assert.match(read('volume-drawer.js'), /setAttribute\('aria-label', '删除规则 ' \+ String\(row\.path_regex/, '规则删除');
});
