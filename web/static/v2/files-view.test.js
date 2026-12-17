// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
// files-view.test.js —— 读面契约：聚合列表「部分卷读取失败」提示文案。

const test = require('node:test');
const assert = require('node:assert');
const m = require('./files-view.js');
const fs = require('node:fs');
const path = require('node:path');

test('fileBadge：扩展名 → 类型方块（大小写不敏感；按大类着色）', () => {
  assert.deepStrictEqual(m.fileBadge('photo.PNG', false), { text: 'PNG', cls: 'ftile ftile-img' });
  assert.deepStrictEqual(m.fileBadge('clip.mp4', false), { text: 'MP4', cls: 'ftile ftile-vid' });
  assert.deepStrictEqual(m.fileBadge('readme.md', false), { text: 'MD', cls: 'ftile ftile-doc' });
  assert.deepStrictEqual(m.fileBadge('data.csv', false), { text: 'CSV', cls: 'ftile ftile-sheet' });
  assert.deepStrictEqual(m.fileBadge('backup.tar.gz', false), { text: 'GZ', cls: 'ftile ftile-arch' });
  assert.deepStrictEqual(m.fileBadge('main.go', false), { text: 'GO', cls: 'ftile ftile-code' });
});

test('fileBadge：目录/无扩展名/超长「扩展名」都不得编造类型', () => {
  assert.deepStrictEqual(m.fileBadge('docs', true), { text: 'DIR', cls: 'ftile ftile-dir' });
  assert.deepStrictEqual(m.fileBadge('Makefile', false), { text: 'FILE', cls: 'ftile ftile-file' });
  // `.bashrc`：点在第 0 位 ⇒ 不是扩展名（否则会显示成「BASHRC」）。
  assert.deepStrictEqual(m.fileBadge('.bashrc', false), { text: 'FILE', cls: 'ftile ftile-file' });
  // `archive.20261217`：5 位以上多半是文件名的一部分。
  assert.deepStrictEqual(m.fileBadge('archive.20261217', false), { text: 'FILE', cls: 'ftile ftile-file' });
  assert.deepStrictEqual(m.fileBadge('name.', false), { text: 'FILE', cls: 'ftile ftile-file' });
  assert.deepStrictEqual(m.fileBadge(null, false), { text: 'FILE', cls: 'ftile ftile-file' });
});

test('fileBadge：未知扩展名照常显示扩展名但用中性色（不猜分类）', () => {
  assert.deepStrictEqual(m.fileBadge('report.xyz', false), { text: 'XYZ', cls: 'ftile ftile-file' });
});

test('fileBadge 的每个类型方块类都必须在 components.css 有定义（防只加类不写样式）', () => {
  const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
  const samples = ['a.png', 'a.mp4', 'a.mp3', 'a.pdf', 'a.csv', 'a.zip', 'a.go', 'a.xyz', 'a'];
  for (const n of samples) {
    for (const c of m.fileBadge(n, false).cls.split(/\s+/)) {
      assert.ok(css.includes('.' + c), `components.css 缺少 .${c}（类名会被静默忽略，只能在真机看出来）`);
    }
  }
  assert.ok(css.includes('.ftile-dir'), 'components.css 缺少 .ftile-dir');
});

test('partialHintText：点名失败卷（去空/去重/保序）', () => {
  assert.strictEqual(
    m.partialHintText([' v2 ', '', 'v2', null, 'v3']),
    '部分卷读取失败，结果可能不完整：v2、v3（可稍后点「刷新」重试）'
  );
});

test('partialHintText：无卷名也给明确结论（不得静默）', () => {
  assert.strictEqual(
    m.partialHintText([]),
    '部分卷读取失败，结果可能不完整（可稍后点「刷新」重试）'
  );
  assert.strictEqual(
    m.partialHintText(undefined),
    '部分卷读取失败，结果可能不完整（可稍后点「刷新」重试）'
  );
});

test('调用点：列表响应带 partial 时必须提示（不得静默）', () => {
  // 纯函数用例保护不了调用点：把 load() 里的 `if (payload.partial) showPartial(...)` 删掉，
  // 文案函数照样绿 ⇒ 这里直接断言调用形态。
  const fs = require('node:fs');
  const path = require('node:path');
  const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
  assert.ok(src.indexOf('payload.partial') !== -1, 'load() 必须判断 payload.partial');
  assert.ok(src.indexOf('showPartial(') !== -1, 'load() 必须调用 showPartial(...)');
});

test('truncatedHintText：截断必须说清「没读完」（与 partial 区分）', () => {
  const t = m.truncatedHintText();
  assert.ok(t.indexOf('截断') !== -1, '文案必须点明截断: ' + t);
  assert.ok(t.indexOf('缩小关键词') !== -1, '文案必须给可执行建议: ' + t);
});

test('调用点：列表响应带 truncated 时必须提示', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
  assert.ok(src.indexOf('payload.truncated') !== -1, 'load() 必须判断 payload.truncated');
  assert.ok(src.indexOf('truncatedHintText()') !== -1, 'load() 必须调用 truncatedHintText()');
});
