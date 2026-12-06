// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 版本列表的「结果是否完整」提示（纯函数判据）。
//
// 缺陷（2026-12-04 审计）：`GET /api/versions` 此前整表返回、既不限流也不标注截断；
// 现在服务端会因 `limit` 截页，UI 必须把「还有更早的版本」说出来 —— 否则用户以为历史只有这些。
//
// 注：`files-inspector.js` 在 Node 下会因 `typeof document === 'undefined'` 提前 return
// （浏览器视图），故这里用**源码抽取**求值（与 volumes_user_state.test.js 同一手法）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'files-inspector.js'), 'utf8');

function versionsNoticeFn() {
  const start = src.indexOf('function versionsNotice');
  const end = src.indexOf('function loadVersions');
  assert.ok(start > 0 && end > start, '找不到 versionsNotice');
  return new Function(src.slice(start, end) + '; return versionsNotice;')();
}

test('versionsNotice: 仅 truncated===true 时提示；其余空串', () => {
  const f = versionsNoticeFn();
  assert.strictEqual(f({ truncated: true }), '仅显示最近一批历史版本（更早的未列出）');
  assert.strictEqual(f({ truncated: false }), '');
  assert.strictEqual(f({}), '');
  assert.strictEqual(f(null), '');
  assert.strictEqual(f({ truncated: 'true' }), ''); // 弱类型不算
});

test('versionsNotice: 文案必须整句命中词典；渲染点必须真的用它', () => {
  const f = versionsNoticeFn();
  const notice = f({ truncated: true });
  const i18nSrc = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
  assert.ok(i18nSrc.includes('"' + notice + '"'), '词条缺失: ' + notice);
  // 调用点（防止函数写好了却没人调）。
  assert.match(src, /var notice = versionsNotice\(body\)/, 'loadVersions 必须调用 versionsNotice');
  assert.match(src, /ver-truncated/, '提示节点必须可被 e2e 定位');
});
