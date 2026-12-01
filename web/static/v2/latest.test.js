// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// latest.js 单测（node --test）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const latest = require('./latest.js');

test('track：同通道只有最后一次是 current', () => {
  latest.reset();
  const a = latest.track('files');
  const b = latest.track('files');
  const c = latest.track('files');
  assert.strictEqual(a.current(), false);
  assert.strictEqual(a.stale(), true);
  assert.strictEqual(b.current(), false);
  assert.strictEqual(c.current(), true, '最后一次必须仍然 current');
});

test('track：**不同通道互不影响**（并发请求不能被误判为过期）', () => {
  latest.reset();
  const tasks = latest.track('tasks');
  const groups = latest.track('groups');
  const syncs = latest.track('syncs');
  // 三个并发请求各自都是自己通道里最新的 —— 都必须可渲染。
  assert.strictEqual(tasks.current(), true);
  assert.strictEqual(groups.current(), true);
  assert.strictEqual(syncs.current(), true);
});

test('track：同通道交错 —— 先发出的请求后返回时必须被丢弃', () => {
  latest.reset();
  const reqA = latest.track('files'); // 点卷 A
  const reqB = latest.track('files'); // 再点卷 B
  assert.strictEqual(reqB.current(), true);
  assert.strictEqual(reqA.current(), false);
  assert.strictEqual(reqA.stale(), true);
});

test('track：seq 同通道单调递增（可用于排障日志）', () => {
  latest.reset();
  const a = latest.track('x');
  const b = latest.track('x');
  assert.ok(b.seq > a.seq, `seq 应递增：${a.seq} → ${b.seq}`);
});

test('track：缺省通道名为 default', () => {
  latest.reset();
  const a = latest.track();
  const b = latest.track();
  assert.strictEqual(a.key, 'default');
  assert.strictEqual(a.current(), false, '同 default 通道内应互相取代');
  assert.strictEqual(b.current(), true);
});

test('reset：清掉某通道后重新计数（不影响其它通道）', () => {
  latest.reset();
  latest.track('a');
  const otherBefore = latest.track('b');
  latest.reset('a');
  const aAfter = latest.track('a');
  assert.strictEqual(aAfter.current(), true);
  assert.strictEqual(otherBefore.current(), true, '其它通道不应被 reset 影响');
});
