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
