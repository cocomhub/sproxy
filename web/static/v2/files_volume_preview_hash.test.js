// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// files_volume_preview_hash.test.js：文件页 URL 可直接指定 volume / preview（2026-12-22）。
//
// 需求：sdserver / 外部链接需要自包含的 sproxy Web UI 查看链接，不依赖浏览器 localStorage：
//   #/files[/<dir>]?volume=<卷>&q=<搜索词>&preview=<文件名>
// - 显式 volume 优先级高于 localStorage，且只在显式指定/手动切卷时才写入 URL（旧链接零回归）；
// - preview 在列表加载完成后自动打开，同一视图键只自动一次。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('hash 参数统一解析 volume/preview', () => {
  assert.match(src, /function hashParam\(name\)/);
  assert.match(src, /function volumeFromHash\(\)[\s\S]*?hashParam\('volume'\)\.trim\(\)/);
  assert.match(src, /function previewFromHash\(\)[\s\S]*?hashParam\('preview'\)\.trim\(\)/);
});

test('hashForSubdir 仅在显式卷时携带 volume，并支持 preview', () => {
  assert.match(src, /function hashForSubdir\(subdir, q, preview\)/);
  assert.match(src, /if \(state\.explicitVolume && state\.volume\) \{ params\.push\('volume=' \+ encodeURIComponent\(state\.volume\)\); \}/);
  assert.match(src, /if \(preview\) \{ params\.push\('preview=' \+ encodeURIComponent\(preview\)\); \}/);
});

test('深链 volume 优先于 localStorage，并在首个 load 前生效', () => {
  const initSeg = src.slice(src.indexOf('function init()'), src.indexOf('function init()') + 600);
  assert.match(initSeg, /var initialHashVolume = volumeFromHash\(\);/);
  assert.match(initSeg, /state\.explicitVolume = true;/);
  assert.match(src, /function applyHashVolume\(\)/);
  const loadSeg = src.slice(src.indexOf('function load(reset)'), src.indexOf('var path = listPath();'));
  assert.match(loadSeg, /applyHashVolume\(\);/, 'load 必须先应用 URL 里的 volume');
  assert.match(loadSeg, /applyQueryFromHash\(\);/);
  // 显式卷分支不得写 localStorage（保持用户本地偏好不受深链影响）。
  const volSeg = src.slice(src.indexOf('function loadVolumes()'), src.indexOf('function readSort()'));
  assert.match(volSeg, /if \(state\.knownVolumes\.indexOf\(hashVol\) >= 0\)/);
  assert.match(volSeg, /state\.volume = hashVol;/);
  assert.match(volSeg, /state\.explicitVolume = true;/);
  assert.match(volSeg, /var invalidHashVol = '';/);
  assert.match(volSeg, /toastTemplate\('warn', '指定的卷不存在：\{\{name\}\}', \{ name: invalidHashVol \}\)/);
});

test('手动切卷把卷写进 URL；选全部卷则移除 volume', () => {
  const seg = src.slice(src.indexOf("vol.addEventListener('change'"), src.indexOf("var search = el('v2-search');"));
  assert.match(seg, /state\.explicitVolume = !!state\.volume;/);
  assert.match(seg, /rememberVolume\(state\.volume\);/);
  assert.match(seg, /history\.replaceState\(null, '', hashForSubdir\(target\)\)/);
});

test('preview 深链在列表就绪后自动打开且同一视图键只一次', () => {
  assert.match(src, /function maybeOpenPreviewFromHash\(\)/);
  assert.match(src, /state\.previewOpenedKey === key/);
  assert.match(src, /window\.v2preview\.open\(want\)/);
  const loadSeg = src.slice(src.indexOf('function load(reset)'), src.indexOf('function describeError'));
  assert.match(loadSeg, /maybeOpenPreviewFromHash\(\);/, '列表成功后必须尝试打开 preview');
});

test('新增 toast 文案已登记 i18n 词典', () => {
  assert.ok(dict.includes('"指定的卷不存在：{{name}}": "Specified volume does not exist: {{name}}"'));
  assert.ok(dict.includes('"找不到要预览的文件：{{name}}": "Preview file not found: {{name}}"'));
});
