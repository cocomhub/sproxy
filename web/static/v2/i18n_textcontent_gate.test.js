// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// i18n_textcontent_gate.test.js：`[data-i18n]` 元素的结构约束（防「翻一次语言把控件删掉」）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：`applyTexts` 对 `[data-i18n]` 用的是
// `n.textContent = 词典值` —— 它会把**子元素全部清空**。给 `<label>池名<br><input></label>`
// 加 `data-i18n` 后，首次切换语言就把 `<br>` 与 `<input>` 删掉了：
// 缓存池「新建」表单直接消失，e2e 卡在「填池名」超时（30s）。
//
// 约束：`[data-i18n]` 只能挂在**纯文本叶子**上；带子控件的标签要把文案放进
// `<span data-i18n>`，让 i18n 只替换那段文本。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

// 粗暴但足够的解析：从 `<tag ... data-i18n="k" ...>` 起找同名闭合标签，看内部是否含控件。
function i18nElements(src) {
  const out = [];
  const re = /<([a-zA-Z][\w-]*)([^>]*\bdata-i18n="([^"]+)"[^>]*)>/g;
  let m;
  while ((m = re.exec(src))) {
    const tag = m[1];
    const key = m[3];
    const rest = src.slice(m.index + m[0].length);
    const close = rest.indexOf('</' + tag + '>');
    out.push({ tag, key, inner: close >= 0 ? rest.slice(0, close) : '', start: m.index });
  }
  return out;
}

test('[data-i18n] 元素内部不得含表单控件（会被子元素清空）', () => {
  const bad = i18nElements(html)
    .filter((e) => /<(input|select|textarea|button)\b/i.test(e.inner))
    .map((e) => `${e.tag}[${e.key}]`);
  assert.deepEqual(bad, [], '这些 data-i18n 元素里有控件，切语言会把它们删掉；请把文案放进 <span data-i18n>');
});

test('[data-i18n] 元素内部不得有 <br>（同样会被清空，导致标签与控件粘连）', () => {
  const bad = i18nElements(html)
    .filter((e) => /<br\b/i.test(e.inner))
    .map((e) => `${e.tag}[${e.key}]`);
  assert.deepEqual(bad, [], '带 <br> 的标签请用 <span data-i18n> 包住文案');
});

test('每个 data-i18n 键都在 zh/en 词典里（否则会显示键名或英文不生效）', () => {
  const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
  const keys = [...new Set(i18nElements(html).map((e) => e.key))].filter((k) => k.indexOf('.') > 0);
  const zhStart = dict.indexOf('zh: {');
  const enStart = dict.indexOf('en: {');
  const zh = dict.slice(zhStart, enStart);
  const en = dict.slice(enStart);
  const missing = [];
  for (const k of keys) {
    const t = `'${k}'`;
    if (zh.indexOf(t) < 0) { missing.push('zh:' + k); }
    if (en.indexOf(t) < 0) { missing.push('en:' + k); }
  }
  assert.deepEqual(missing, [], '词典缺项');
});

test('[data-i18n] 元素不得有**元素子节点**（applyTexts 用 textContent= 会清空）', () => {
  // 真实缺陷（2026-12-10）：`<button class="rail-item" data-i18n="cs.overview"><span class="rail-ico">◇</span>
  // <span class="rail-txt">概览</span></button>` —— 首次切换/应用语言就把图标与文字 span 删掉，
  // 左栏折叠成 56px 图标栏后变成**一排空白按钮**。规矩：data-i18n 只能挂在纯文本叶子上。
  const bad = i18nElements(html)
    .filter((e) => /<[a-zA-Z]/.test(e.inner))
    .map((e) => `${e.tag}[${e.key}]`);
  assert.deepEqual(bad, [], '这些 data-i18n 元素含子元素，会被清空；请把 data-i18n 移到承载文案的叶子元素上');
});
