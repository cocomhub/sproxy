// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// batch_delete_progress.test.js 锁定「批量删除的进行中反馈」。
//
// 缺陷（2026-12-05）：目录必须逐个 /rmdir（无批量族），50 个目录 = 50 次串行请求；
// 但 `onOk` 不返回 Promise ⇒ 对话框立刻关闭，之后长时间无任何反馈（用户以为没生效，会再点一次）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');

test('批量删除的 onOk 必须返回 Promise（对话框保持打开 + Ok busy）', () => {
  assert.match(src, /return run\(chain, T\('toast\.deleted'\)/, 'onOk 必须返回 run(...) 的 Promise');
});

test('目录逐个删除时更新进度文案', () => {
  assert.match(src, /msgEl\.textContent = '删除中 ' \+ done \+ '\/' \+ total/, '进度写进对话框消息');
  assert.match(src, /if \(!msgEl \|\| total < 2\) \{ return; \}/, '单文件删除不显示进度（避免噪音）');
  // 目录链与批量文件族都要 tick（否则「还剩几个目录」与文件阶段衔接不上）。
  const ticks = src.split('tick();').length - 1;
  assert.ok(ticks >= 2, '目录链与文件批次都应 tick，实际 ' + ticks);
});

// ── 输入对话框（新建目录/重命名）的校验错误（2026-12-05）──
//
// 缺陷：校验失败只弹全局 toast（不关联字段、框已关无法就地改正），与 v2confirm 的字段错误契约不一致。
test('输入对话框的校验错误显示在框内并关联输入框', () => {
  const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
  assert.match(src, /id="v2-dlg-err" class="muted" role="alert" aria-live="assertive"/, '错误块必须是 alert');
  assert.match(src, /dlg\.input\.setAttribute\('aria-invalid', 'true'\)/, '输入框要标无效');
  assert.match(src, /dlg\.input\.setAttribute\('aria-describedby', 'v2-dlg-err'\)/, '错误要关联到输入框');
  assert.match(src, /if \(!v\.ok\) \{ showDialogErr\(v\.reason\); return; \}/, '校验失败走框内错误而不是 toast');
  assert.match(src, /showDialogErr\(''\);   \/\/ 清掉上一次会话遗留的错误/, '打开时要清上一次的错误');
});

// ── 输入对话框：失败时保留输入（2026-12-07）──
test('输入对话框：动作异步完成、失败留在框内（不先关框）', () => {
  const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
  // 必须先拿回调结果再决定是否关框。
  assert.match(src, /var out;\n    try \{\n      out = cb\(value\);/, '必须先执行回调拿到 Promise');
  assert.match(src, /out\.then\(function \(msg\) \{\n      closeDialog\(\);/, '成功后才关框');
  assert.match(src, /showDialogErr\(errText\(err, '操作'\)\)/, '失败原因显示在框内');
  // rename / mkdir 必须把 Promise 交回对话框（否则 submitDialog 无从等待）。
  assert.match(src, /return runDialog\(api\.json\('POST', '\/rename/, 'rename 要 return');
  assert.match(src, /return runDialog\(api\.json\('POST', '\/mkdir/, 'mkdir 要 return');
  // runDialog 成功要刷新列表（并登记焦点归位）。
  assert.match(src, /function runDialog\(promise, okMsg\)/, '必须有 runDialog');
  assert.match(src, /view\(\)\.load\(\);\n      \}\n      return msg;/, 'runDialog 成功后刷新列表');
});

test('输入对话框每次打开都复位 Ok（否则上次「处理中…」的禁用会泄漏到下次）', () => {
  const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
  assert.match(src, /dlg\.ok\.disabled = false;\n    dlg\.ok\.className/, 'openDialog 必须复位 Ok 的禁用态');
});
