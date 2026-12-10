// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// upload_announce.test.js：上传面板**不能**用 aria-live 播报百分比，只播状态迁移。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：`#v2-uploads` 容器带 `aria-live="polite"`，
// 而每行进度文案每几百毫秒就变一次（`44% · 3.7 MB/s · 剩余 1s`）⇒ 读屏被百分比刷屏，
// 一句完整的话都要等整轮上传结束才听得完。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
const i18n = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('上传容器不再声明 aria-live', () => {
  const m = html.match(/<div class="uploads" id="v2-uploads"[^>]*>/);
  assert.ok(m, '缺少上传容器');
  assert.ok(!/aria-live/.test(m[0]), '容器不能 aria-live（进度文案会刷屏）');
});

test('状态迁移走 v2dom.announce，且用整句模板 + 命名占位符', () => {
  assert.match(src, /function announceUpload\(msg\)/);
  assert.match(src, /function uploadSay\(tpl, name\)/);
  assert.match(src, /announceUpload\(uploadSay\('开始上传 \{\{name\}\}', file\.name\)\);/);
  assert.match(src, /announceUpload\(uploadSay\('已上传 \{\{name\}\}', file\.name\)\);/);
  assert.match(src, /announceUpload\(uploadSay\('上传失败 \{\{name\}\}', file\.name\)\);/);
  // 不允许拼接（英文模式会留中文碎片）。
  assert.ok(!src.includes("'开始上传 ' + file.name"), '不得拼接播报文案');
  for (const k of ['开始上传 {{name}}', '已上传 {{name}}', '上传失败 {{name}}']) {
    assert.ok(i18n.includes(`"${k}"`), `词典缺 ${k}`);
  }
});
