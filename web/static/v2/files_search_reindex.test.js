// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// files_search_reindex.test.js：搜索 0 匹配时必须给「重建索引并重试」的出路。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：搜索走**内存索引**，列表走实时扫描。
// 刚上传的文件或非正常退出（快照还没落盘）后，索引可能落后 ⇒ 列表里看得见文件、
// 搜索却说「没有匹配」——用户会以为文件丢了，而且界面上**没有任何**修复入口。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const view = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const i18n = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('搜索空结果的状态区带「重建索引并重试」按钮', () => {
  assert.match(html, /<button class="btn btn-sm" id="v2-files-reindex" type="button" hidden>重建索引并重试<\/button>/);
  assert.match(view, /var reindex = el\('v2-files-reindex'\);/);
  assert.match(view, /if \(reindex\) \{ reindex\.addEventListener\('click', forceRefresh\); \}/);
});

test('只有搜索空结果才显示该按钮（目录为空/失败横幅不显示）', () => {
  // setState 的第 5 个参数控制显隐；默认先把按钮藏起来。
  assert.match(view, /var re = el\('v2-files-reindex'\);\n    if \(re\) \{ re\.hidden = true; \}/);
  assert.match(view, /if \(re\) \{ re\.hidden = !reindex; \}/);
  const i = view.indexOf("if (state.query) {");
  assert.ok(i > 0, '缺少搜索空结果分支');
  const seg = view.slice(i, i + 900);
  assert.match(seg, /setState\('empty', msg, false, 'search-index-maybe-stale', true\)/);
});

test('提示文案是整句模板 + 命名占位符（不拼接），并进词典', () => {
  assert.match(view, /var tpl = '没有匹配「\{\{q\}\}」的文件。若刚上传过，索引可能尚未包含它 —— 可重建索引后重试。';/);
  assert.ok(!view.includes("'没有匹配「' + state.query + '」"), '不得拼接（英文模式会留中文碎片）');
  assert.ok(i18n.includes('"没有匹配「{{q}}」的文件。若刚上传过'), '词典必须收录该整句');
});
