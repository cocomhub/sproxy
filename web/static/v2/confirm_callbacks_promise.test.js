// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// confirm_callbacks_promise.test.js：破坏性确认框的 onOk **必须返回 Promise**。
//
// 缺陷（2026-12-05）：`v2confirm` 见到 Promise 才会保持对话框打开、把 Ok 改成「处理中…」并阻止
// 二次提交；不返回 Promise ⇒ 框立刻关闭，慢操作期间用户看不到任何进展（批量删除已单独修，这里是
// 单条删除 / 清空回收站 / 改删除模式三处漏网）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');

test('单条删除的 onOk 返回 run(...)', () => {
  // run(<请求 Promise>)：`req` 由 deleteSingleWithHardFallback 返回（软删→确认→硬删的重试
  // 仍是一个 Promise，对话框据它保持打开/显示处理中）。
  assert.match(read('files-actions.js'), /return run\(req/, '单条删除必须返回 Promise');
});

test('清空回收站返回请求 Promise', () => {
  assert.match(read('trash.js'), /return api\.json\('POST', '\/api\/trash\/empty\?all=1'/,
    '清空回收站可能删除大量文件，必须让对话框保持打开');
});

test('「改为直接删除」的 commit 返回请求 Promise', () => {
  assert.match(read('settings.js'), /var commit = function \(\) \{ return api\.json\('PUT', '\/api\/ui\/prefs'/,
    'commit 必须返回 Promise（确认框据此保持打开）');
});
