// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// file_trigger_focusable.test.js：文件选择类入口必须**键盘可达**。
//
// 缺陷（2026-12-13 逐路由按 Tab 实测）：
//  - 上传入口是 `<label for="v2-upload-input">`，而 file input 带 `hidden`
//    ⇒ 两者都不在 Tab 序列里，**键盘用户完全无法上传**（文件页的核心动作）。
//  - 传输页「导入 TSV」是同一个模式（label + hidden input）⇒ 同样不可达。
//
// 判据：任何「文件选择」入口都必须是一个**真实可聚焦控件**（button），
// 由它去 `input.click()`；不得依赖 `<label for>` 代理 hidden input。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const filesView = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const filesActions = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('上传入口是真实按钮，且接线到 file input', () => {
  assert.match(html, /<button[^>]*id="v2-upload-open"[^>]*>/, '上传触发器必须是 <button>');
  assert.ok(!/label[^>]*for="v2-upload-input"/.test(html), '不得再用 label[for] 代理 hidden input');
  assert.match(filesActions, /upOpen\.addEventListener\('click'/, '按钮必须接线');
  assert.match(filesActions, /upInput\.click\(\)/, '点击应触发原生文件选择器');
  // 禁用态（聚合视图）要给原因，不能静默
  assert.match(filesActions, /aria-disabled'\) === 'true'/, '禁用态点击必须给出原因');
});

test('导入 TSV 入口同样是按钮', () => {
  assert.match(html, /<button[^>]*id="v2-cs-tasks-import-open"[^>]*>/, '导入触发器必须是 <button>');
  assert.ok(!/label[^>]*for="v2-cs-tasks-import"/.test(html), '不得再用 label[for]');
  assert.match(consoleSrc, /impOpen\.addEventListener\('click'/, '按钮必须接线');
});

test('全站不得有指向 hidden file input 的 label[for]', () => {
  const labels = [...html.matchAll(/<label[^>]*for="([^"]+)"/g)].map((m) => m[1]);
  for (const id of labels) {
    const re = new RegExp('<input[^>]*id="' + id + '"[^>]*type="file"[^>]*hidden|<input[^>]*type="file"[^>]*id="' + id + '"[^>]*hidden');
    assert.ok(!re.test(html), `label[for="${id}"] 指向 hidden file input ⇒ 键盘不可达`);
  }
});

test('上传闸门读取按钮的 aria-disabled（不是 label）', () => {
  const i = filesView.indexOf('function syncUploadGate(');
  const body = filesView.slice(i, filesView.indexOf('\n  }', i));
  assert.match(body, /var trigger = el\('v2-upload-open'\);/);
  assert.match(body, /trigger\.setAttribute\('aria-disabled'/, '按钮用 aria-disabled（原生 disabled 会让读屏听不到原因）');
  assert.ok(!/label\[for="v2-upload-input"\]/.test(body), '不得再查 label');
});
