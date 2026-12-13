// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// file_selection_persist.test.js：文件页的勾选必须「刷新保留、导航清空」。
//
// 缺陷（2026-12-13 浏览器实测）：勾了 2 项后点「刷新」或上传一个文件（都触发列表重载），
// 选中被**静默清空**（`renderRows` 第一件事就是 `state.selected = {}`）。
// 后果：勾 10 项准备批量删除，中间刷新一下 => 批量按钮变灰、或只作用于之后新勾的几项。
//
// 判据：
//  - **导航类变化**（子目录 / 搜索词 / 排序 / 切卷）=> 清空（选中项不再可见）；
//  - **纯数据刷新**（刷新按钮 / 上传完成）=> 保留，并且渲染时把勾选状态画回来；
//  - 保留后要 `prune`：文件被删/改名后不得留下幽灵选中项。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');

function body(name) {
  const i = src.indexOf('function ' + name + '(');
  assert.ok(i > 0, '找不到 ' + name);
  let depth = 0;
  for (let j = i; j < src.length; j += 1) {
    if (src[j] === '{') { depth += 1; }
    if (src[j] === '}') {
      depth -= 1;
      if (depth === 0) { return src.slice(i, j + 1); }
    }
  }
  throw new Error('unterminated ' + name);
}

test('renderRows 不得无条件清空选择', () => {
  const b = body('renderRows');
  assert.ok(!/state\.selected\s*=\s*Object\.create\(null\)/.test(b), 'renderRows 里不得清空 state.selected');
});

test('load 用「视图指纹」决定清空（指纹不含 volume：它异步确定会误判）', () => {
  const b = body('load');
  assert.match(b, /var viewKey = \[subdir, state\.query \|\| '', state\.sort, state\.order\]\.join\('\|'\);/);
  assert.ok(!/viewKey = \[[^\]]*state\.volume/.test(b), '指纹不得包含 volume（首次为空、之后变 default ⇒ 误清空）');
  assert.match(b, /if \(state\.viewKey !== viewKey\) \{\s*\n\s*state\.selected = Object\.create\(null\);/);
});

test('切卷是导航 ⇒ 显式清空选择', () => {
  const i = src.indexOf("vol.addEventListener('change'");
  assert.ok(i > 0, '找不到卷切换处理器');
  const seg = src.slice(i, i + 600);
  assert.match(seg, /state\.selected = Object\.create\(null\);/, '切卷时必须清空（否则会作用到另一张卷的文件）');
});

test('渲染时把勾选画回来（UI 与选择集合一致）', () => {
  const b = body('buildRow');
  assert.match(b, /if \(state\.selected && state\.selected\[file\.name\]\) \{ cb\.checked = true; \}/);
});

test('保留选择后必须 prune 掉已不存在的文件', () => {
  assert.match(src, /function pruneSelection\(\)/);
  assert.match(body('load'), /pruneSelection\(\);/);
  assert.match(body('pruneSelection'), /delete state\.selected\[k\]/);
});
