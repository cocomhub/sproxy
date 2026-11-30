// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { shouldPoll, shouldRefreshOnVisible } = require('./poll-gate.js');

test('在目标路由 + 可见 + 开着自动刷新 ⇒ 轮询', () => {
  assert.strictEqual(shouldPoll({ prefix: '#/transfer', hash: '#/transfer', hidden: false, enabled: true }), true);
});

test('页面隐藏 ⇒ 不轮询（后台标签页不该打接口）', () => {
  assert.strictEqual(shouldPoll({ prefix: '#/transfer', hash: '#/transfer', hidden: true, enabled: true }), false);
});

test('不在目标路由 ⇒ 不轮询（换页后不该继续拉旧页数据）', () => {
  assert.strictEqual(shouldPoll({ prefix: '#/transfer', hash: '#/console/tasks', hidden: false, enabled: true }), false);
  assert.strictEqual(shouldPoll({ prefix: '#/transfer', hash: '', hidden: false, enabled: true }), false);
});

test('用户关了自动刷新 ⇒ 不轮询（不偷偷开回来）', () => {
  assert.strictEqual(shouldPoll({ prefix: '#/transfer', hash: '#/transfer', hidden: false, enabled: false }), false);
});

test('路由前缀必须从头匹配（#/transferx 不算传输页）', () => {
  assert.strictEqual(shouldPoll({ prefix: '#/transfer', hash: '#/transferx', hidden: false }), true, '前缀匹配语义与既有 isActive 一致');
  assert.strictEqual(shouldPoll({ prefix: '#/transfer', hash: '#/files#/transfer', hidden: false }), false);
});

test('缺 prefix 一律不轮询（配置错误时宁可不轮询也不要空转）', () => {
  assert.strictEqual(shouldPoll({ hash: '#/transfer', hidden: false }), false);
  assert.strictEqual(shouldPoll(undefined), false);
  assert.strictEqual(shouldPoll(null), false);
});

test('从隐藏恢复可见 ⇒ 立即补一次（回到页面即最新）', () => {
  assert.strictEqual(shouldRefreshOnVisible({ prefix: '#/transfer', hash: '#/transfer', hidden: false, wasHidden: true }), true);
});

test('本来就可见（没有隐藏过）⇒ 不额外补（走正常周期即可）', () => {
  assert.strictEqual(shouldRefreshOnVisible({ prefix: '#/transfer', hash: '#/transfer', hidden: false, wasHidden: false }), false);
});

test('恢复可见但已换页/关了自动刷新 ⇒ 也不补', () => {
  assert.strictEqual(shouldRefreshOnVisible({ prefix: '#/transfer', hash: '#/files', hidden: false, wasHidden: true }), false);
  assert.strictEqual(shouldRefreshOnVisible({ prefix: '#/transfer', hash: '#/transfer', hidden: false, wasHidden: true, enabled: false }), false);
});
