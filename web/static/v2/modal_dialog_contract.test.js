// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// modal_dialog_contract.test.js：动态创建的模态必须遵守同一套「对话框契约」。
//
// 缺陷（2026-12-13 真实浏览器实测）：
//  1. `role="dialog"` 却**没有可访问名**（缺 `aria-labelledby`）⇒ 读屏只报「对话框」，
//     用户听不到这是「新建目录」还是「重命名」（WCAG 4.1.2）；
//  2. 「批量重命名」与「创建用户卷」两个动态模态**没有 Esc 关闭**（只有取消按钮）；
//  3. 「批量重命名」的**组合校验只弹全局 toast**（框内无错误、字段无 aria-invalid）；
//  4. 「创建用户卷」的所有校验与服务端失败都写**页面级 banner** —— 被模态遮罩盖住，
//     用户点「创建」后框内一片安静（实测：非法名称 → 400，零反馈）。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const actions = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
const volumes = fs.readFileSync(path.join(__dirname, 'volumes-console.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');

test('每个 role="dialog" 都必须有 aria-labelledby（指向真实存在的标题 id）', () => {
  const segs = [];
  [actions, volumes, html].forEach((src) => {
    // 匹配 role="dialog" 所在的标签，取它的 aria-labelledby
    const re = /role="dialog"[^>]*/g;
    let m;
    while ((m = re.exec(src)) !== null) { segs.push(m[0]); }
  });
  assert.ok(segs.length >= 5, `扫描到的 dialog 太少（${segs.length}）`);
  for (const tag of segs) {
    // 可访问名二选一：`aria-labelledby`（跟着可见标题，语言自动跟随）或 `aria-label`
    // （静态中文也可，`applyAttrs` 会按词典翻译）。
    const named = /aria-labelledby="[^"]+"/.test(tag) || /aria-label="[^"]+"/.test(tag);
    assert.ok(named, `dialog 缺可访问名（aria-labelledby / aria-label）: ${tag.slice(0, 60)}`);
  }
  // 动态模态的标题 id 必须真的出现在同一文件里
  assert.match(actions, /id="v2-dlg-title"/);
  assert.match(actions, /aria-labelledby="v2-dlg-title"/);
  assert.match(actions, /id="v2-br-title"/);
  assert.match(actions, /aria-labelledby="v2-br-title"/);
  assert.match(volumes, /id="v2-vc-title"/);
  assert.match(volumes, /aria-labelledby="v2-vc-title"/);
});

test('动态模态必须能用 Esc 关闭（否则键盘用户被困）', () => {
  // 两处都注册了 keydown 且判断 Escape，并在关闭时移除监听
  assert.match(actions, /var onEsc = function \(e\) \{ if \(e\.key === 'Escape'\) \{ e\.preventDefault\(\); close\(\); \} \};/);
  assert.match(volumes, /var onEsc = function \(e\) \{ if \(e\.key === 'Escape'\) \{ e\.preventDefault\(\); close\(\); \} \};/);
  const add = (actions.match(/document\.addEventListener\('keydown', onEsc\)/g) || []).length +
    (volumes.match(/document\.addEventListener\('keydown', onEsc\)/g) || []).length;
  assert.ok(add >= 2, `Esc 监听必须成对注册（实际 ${add}）`);
  const rm = (actions.match(/document\.removeEventListener\('keydown', onEsc\)/g) || []).length +
    (volumes.match(/document\.removeEventListener\('keydown', onEsc\)/g) || []).length;
  assert.ok(rm >= 2, '关闭时必须移除监听（否则泄漏/误关别的模态）');
});

test('批量重命名的组合校验落在框内（不是 toast）', () => {
  assert.match(actions, /id="v2-br-err" class="muted" role="alert"/);
  assert.match(actions, /aria-describedby="v2-br-err"/);
  assert.match(actions, /showErr\('请填写前缀或后缀（两者不能同时为空）'\)/);
  assert.ok(!/toast\('warn', '请填写前缀或后缀'\)/.test(actions), '不得再只弹 toast');
});

test('创建用户卷的校验/失败落在框内（不是页面 banner）', () => {
  assert.match(volumes, /id="v2-vc-err" class="muted" role="alert"/);
  assert.match(volumes, /showErr\('卷名称必填', '#v2-vc-name'\)/);
  assert.match(volumes, /showErr\(capParsed\.error, '#v2-vc-cap'\)/);
  assert.match(volumes, /showErr\(errText\(e, '创建卷'\)\)/, '服务端失败也要进框内');
  // 不再用 banner 承载创建卷的错误（会被遮罩挡住）
  assert.ok(!/banner\('卷名称必填'/.test(volumes), '不得再用页面 banner');
});
