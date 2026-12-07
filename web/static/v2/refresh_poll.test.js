// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// refresh_poll.test.js：卷索引重建的异步轮询是**唯一实现**，两个入口都必须复用它。
//
// 缺陷（2026-12-07，人工使用体验）：控制台「刷新卷」发的是**同步**请求 —— 大卷全量重扫 > 5 分钟，
// 用户点一下几分钟没有任何反馈（还会被客户端超时误判为失败），于是再点一次 ⇒ 又一轮全量重扫。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const refresh = fs.readFileSync(path.join(__dirname, 'refresh.js'), 'utf8');
const filesView = fs.readFileSync(path.join(__dirname, 'files-view.js'), 'utf8');
const console_ = fs.readFileSync(path.join(__dirname, 'volumes-console.js'), 'utf8');

test('refresh.js：轮询语义（running=false 结束 + 上限 + 失败如实提示）', () => {
  assert.match(refresh, /\/api\/volumes\/refresh\/status\?volume=/);
  assert.match(refresh, /if \(st && st\.running\) \{/);
  assert.match(refresh, /if \(tries > MAX_POLLS\) \{ throw new Error\('刷新状态轮询超时/);
  assert.match(refresh, /failed \? \('刷新失败：' \+ st\.error\)/);
});

test('文件页与控制台都必须复用 v2refresh.poll（不得各写一份轮询）', () => {
  assert.match(filesView, /return R\.poll\(vol, doneMsg\)/);
  assert.match(console_, /return R\.poll\(name, body && body\.message\)/);
  // 反向判据：两个视图都**不得**再自己打 status 端点。
  assert.ok(!filesView.includes("'/api/volumes/refresh/status?volume='"), '文件页不得自带轮询实现');
  assert.ok(!console_.includes("'/api/volumes/refresh/status?volume='"), '控制台不得自带轮询实现');
});

test('控制台单卷刷新走 async + busy；全部卷保持同步', () => {
  assert.match(console_, /\/api\/volumes\/refresh\?volume=' \+ encodeURIComponent\(name\) \+ '&async=true'/);
  assert.match(console_, /inflightGuard\(btn, function \(\) \{ return refresh\(v\.name\); \}, \{ label: '刷新中…' \}\)/);
  assert.match(console_, /inflightGuard\(r, function \(\) \{ return refresh\(''\); \}, \{ label: '刷新中…' \}\)/);
});
