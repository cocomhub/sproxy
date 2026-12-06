// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const csv = require('./csv.js');

test('cell：始终加引号且内部引号翻倍', () => {
  assert.strictEqual(csv.cell('a,b'), '"a,b"');
  assert.strictEqual(csv.cell('he said "hi"'), '"he said ""hi"""');
  assert.strictEqual(csv.cell(null), '""');
  assert.strictEqual(csv.cell(0), '"0"');
});

test('cell：公式触发字符前置单引号（防 CSV 注入）', () => {
  // 用户上传一个文件名叫 `=cmd|'/c calc'!A1` ⇒ 管理员导出 CSV 用 Excel 打开即执行。
  assert.strictEqual(csv.cell('=1+1'), '"\'=1+1"');
  assert.strictEqual(csv.cell('+SUM(A1)'), '"\'+SUM(A1)"');
  assert.strictEqual(csv.cell('-2+3'), '"\'-2+3"');
  assert.strictEqual(csv.cell('@SUM'), '"\'@SUM"');
  assert.strictEqual(csv.cell('\tx'), '"\'\tx"');
});

test('tsvCell：TAB/换行被替换（TSV 无引号机制，否则整表错位）', () => {
  assert.strictEqual(csv.tsvCell('a\tb'), 'a b');
  assert.strictEqual(csv.tsvCell('a\nb'), 'a b');
  assert.strictEqual(csv.tsvCell('a\r\nb'), 'a b');
  assert.strictEqual(csv.tsvCell('=1+1'), "'=1+1");
  assert.strictEqual(csv.tsvCell('plain'), 'plain');
});

test('row：多单元格拼接', () => {
  assert.strictEqual(csv.row(['a', 'b,c']), '"a","b,c"');
  assert.strictEqual(csv.row([]), '');
});
