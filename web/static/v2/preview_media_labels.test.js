// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// preview_media_labels.test.js：预览的媒体元素必须带**可访问名**，且切换时清干净。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：`<video id="v2-pv-video">` 的 `aria-label` 为空，
// 图片预览的 `alt` 是空串（装饰性语义）——但预览的正是**某个具体文件**，读屏应报出文件名；
// 切换文件时不清理还会把上一个文件的名字留在元素上。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'preview.js'), 'utf8');

test('打开视频时写入文件名作为 aria-label', () => {
  const n = (src.match(/video\.setAttribute\('aria-label', name \|\| ''\);/g) || []).length;
  assert.ok(n >= 2, `文件预览与云任务产物两条路径都要设置（实际 ${n} 处）`);
});

test('图片预览的 alt 用文件名（不是装饰性空串）', () => {
  const n = (src.match(/img\.alt = name \|\| '';/g) || []).length;
  assert.ok(n >= 2, `两条路径都要设置 alt（实际 ${n} 处）`);
  assert.ok(!/img\.hidden = true; img\.removeAttribute\('src'\);$/.test(src.trim().split('\n').filter((l) => l.includes('resetStage')).join('\n')),
    'resetStage 里必须同时清 alt');
});

test('切换/关闭时清掉上一个文件的标签', () => {
  const i = src.indexOf('function resetStage()');
  assert.ok(i > 0, '缺少 resetStage');
  const seg = src.slice(i, i + 420);
  assert.match(seg, /img\.alt = '';/, '必须清图片 alt');
  assert.match(seg, /video\.removeAttribute\('aria-label'\);/, '必须清视频 aria-label');
});
