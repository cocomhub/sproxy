// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// archive_inflight.test.js：打包下载必须接在途保护（禁用 + 「打包中…」）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：归档是服务端**现场打包**（大目录几十秒到几分钟），
// 按钮此前点下去既不变文案也不禁用 ⇒ 用户以为没反应继续点，并发多个 tar.gz 请求
// （每个都在服务端重新读一遍全部文件）。实测连点 3 次发出 3 个请求。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');

test('批量「打包下载」按钮走 guardArchive（带「打包中…」）', () => {
  assert.match(src, /ba\.addEventListener\('click', guardArchive\(ba, archiveSelected\)\)/);
  // guardArchive 内部用唯一实现 v2inflight.guard，并透传 label。
  assert.match(src, /window\.v2inflight\.guard\(btn, fn, \{ label: '打包中…' \}\)/);
});

test('行内「打包下载」也走 guard（按钮是 data-action=archive 的元素）', () => {
  assert.match(src, /if \(act === 'archive'\) \{ guardArchive\(b, function \(\) \{ return archiveDir\(name\); \}\)\(\); return; \}/);
});

test('两个打包函数都返回 Promise（在途保护依赖 thenable）', () => {
  assert.match(src, /function archiveSelected\(\) \{[\s\S]*?return api\.request\('POST', '\/api\/archive'/);
  assert.match(src, /function archiveDir\(name\) \{[\s\S]*?return api\.request\('GET', url\)/);
});
