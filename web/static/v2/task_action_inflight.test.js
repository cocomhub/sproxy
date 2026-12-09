// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// task_action_inflight.test.js：任务行动作按钮（取消/重试/删除…）必须防连点。
//
// 缺陷（2026-12-07，人工使用体验）：点下去按钮不禁用、也无进行中提示 ⇒ 慢网络连点，
// 第二次通常失败（已取消/已不存在）⇒ toast 报「操作失败」，但第一次其实成功了（假失败）。
// 关键陷阱：**链路上每一层都必须把 Promise 交回**，否则 guard 永远拿不到 thenable。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const table = fs.readFileSync(path.join(__dirname, 'cloud-table.js'), 'utf8');
const transfer = fs.readFileSync(path.join(__dirname, 'transfer.js'), 'utf8');
const console_ = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('cloud-table：actionBtn 与 plan 按钮都接 inflightGuard', () => {
  assert.match(table, /b\.addEventListener\('click', inflightGuard\(b, handler\)\);/);
  assert.match(table, /inflightGuard\(b, function \(\) \{ return fire\(plan\.action\); \}\)/);
});

test('cloud-table：fire 透传 Promise（否则 guard 不会禁用）', () => {
  assert.match(table, /if \(o\.onAction\) \{ return o\.onAction\(kind, t\); \}/);
  for (const kind of ['cancel', 'retry', 'delete']) {
    assert.ok(table.includes(`function () { return fire('${kind}'); }`), `actionBtn('${kind}') 回调要 return fire`);
  }
});

test('调用方（console）也必须返回 Promise', () => {
  // 任务表已归传输页，但**引擎只有一份**：`console.js` 的 onAction 必须透传 Promise（在途保护依赖它）。
  // onAction 内部：两个分支都 `return perform(...)`，且失败回调**抛错**（v2confirm 靠 reject 保持框打开）。
  const n = (console_.match(/return window\.v2cloudTable\.perform\(kind, t, api, function \(ok, e\) \{/g) || []).length;
  assert.ok(n >= 2, '普通动作与换链接重试都必须 return perform（含失败抛错），实际 ' + n + ' 处');
  assert.match(console_, /\}, url\);/);
});
