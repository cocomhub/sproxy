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

test('点击/关闭预览时同步 URL 的 preview 参数（保留目录/显式卷/搜索词）', () => {
  assert.match(src, /function syncPreviewHash\(name\)/);
  assert.match(src, /history\.replaceState\(null, '', hashForSubdir\(state\.subdir, state\.query, name \|\| ''\)\)/);
  assert.match(src, /syncPreviewHash: syncPreviewHash/);
  const pv = fs.readFileSync(path.join(__dirname, 'preview.js'), 'utf8');
  const openSeg = pv.slice(pv.indexOf('function open(name)'), pv.indexOf('function openCloudTask'));
  assert.match(openSeg, /syncPreviewHash\(name\)/, '打开文件预览必须把 preview 写入 URL');
  const closeSeg = pv.slice(pv.indexOf('function close()'), pv.indexOf('function toastStart'));
  assert.match(closeSeg, /syncPreviewHash\(''\)/, '关闭文件预览必须移除 preview');
  assert.match(closeSeg, /state\.mode === 'file'/, '云任务预览不得改写文件页 hash');
});

test('预览内复制链接按钮（仅文件模式）已接入 v2copy 且翻译词条齐全', () => {
  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="v2-pv-copy"[^>]*hidden>复制链接</);
  const pv = fs.readFileSync(path.join(__dirname, 'preview.js'), 'utf8');
  assert.match(pv, /function copyCurrentLink\(\)/);
  assert.match(pv, /window\.v2copy\.text\(url, \{ okMsg: '链接已复制' \}\)/);
  const openSeg = pv.slice(pv.indexOf('function open(name)'), pv.indexOf('function openCloudTask'));
  assert.match(openSeg, /copyBtn\.hidden = false/);
  const cloudSeg = pv.slice(pv.indexOf('function openCloudTask'), pv.indexOf('function close()'));
  assert.match(cloudSeg, /cloudCopyBtn\.hidden = true/);
  assert.match(pv, /cp\.addEventListener\('click', copyCurrentLink\)/);
  assert.ok(dict.includes('"复制链接": "Copy link"'));
  assert.ok(dict.includes('"当前环境不支持复制链接": "Copying links is not supported in this environment"'));
});

test('新增 toast 文案已登记 i18n 词典', () => {
  assert.ok(dict.includes('"指定的卷不存在：{{name}}": "Specified volume does not exist: {{name}}"'));
  assert.ok(dict.includes('"找不到要预览的文件：{{name}}": "Preview file not found: {{name}}"'));
});

test('preview 深链：**只在真的打开成功后才记「已自动打开」**（失败不得消费深链）', () => {
  // 2026-12-31：`open()` 在文件不在列表/预览模块未就绪时静默返回；旧实现先记
  // `previewOpenedKey` 再 open ⇒ 一次瞬时错配就把 `?preview=` 永久消费掉（CI 上表现为
  // 预览深链偶发 30s 超时）。判据：赋值必须在 `open(want)` 为真的分支内。
  const seg = src.slice(src.indexOf('function maybeOpenPreviewFromHash()'), src.indexOf('function setState('));
  assert.match(seg, /if \(window\.v2preview && window\.v2preview\.open\(want\)\) \{\s*state\.previewOpenedKey = key;\s*\}/,
    'previewOpenedKey 只能在 open(want) 返回 true 时赋值');
  // 反向：不得再出现「先记 key 再 open」的旧写法。
  assert.ok(!/state\.previewOpenedKey = key;\s*\n\s*if \(window\.v2preview\) \{ window\.v2preview\.open\(want\); \}/.test(seg),
    '不得先消费深链再打开预览');
  // 文件缺失分支仍要消费（提示一次后不反复弹）。
  assert.match(seg, /if \(state\.hasMore\) \{ return; \}\s*\n\s*state\.previewOpenedKey = key;/);
});

test('preview.open 返回是否真的打开（false = 文件不在当前列表）', () => {
  const psrc = fs.readFileSync(path.join(__dirname, 'preview.js'), 'utf8');
  assert.match(psrc, /function open\(name\) \{\s*\n\s*var file = view\(\) \? view\(\)\.file\(name\) : null;\s*\n\s*if \(!file\) \{ return false; \}/,
    'open 找不到文件必须返回 false');
});
