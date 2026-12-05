// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volumes_user_state.test.js 锁定「v2 卷分区必须显示装配失败的用户卷」。
//
// 生产实测（2026-12-05）：用户卷 `vault` 与 `baidu` 争 `mydisk:s` 装配失败，服务端已返回
// `state=disabled` + `reason`（#1699），但 v2 的 `normalizeUserVolumes` **把这两个字段丢掉了**
// —— 典型的「归一化层丢字段」：UI 代码写了徽标分支也永远不触发。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'volumes-console.js'), 'utf8');

test('normalizeUserVolumes 必须透传 state/reason', () => {
  // 行为断言：从源码里抽出函数体单独求值（不引 DOM 依赖）。
  const start = src.indexOf('function normalizeUserVolumes');
  const end = src.indexOf('function statePill');
  assert.ok(start > 0 && end > start, '找不到 normalizeUserVolumes');
  const body = src.slice(start, end);
  const fn = new Function(body + '; return normalizeUserVolumes;')();
  const out = fn({ volumes: [{ name: 'vault', type: 'secretdata', capacity: 0, usage: 0,
    state: 'disabled', reason: '同一源路径被多个封装卷声明' }] });
  assert.equal(out[0].state, 'disabled');
  assert.match(out[0].reason, /同一源路径/);
  // 缺字段 ⇒ active（不把未知当失败）。
  const ok = fn({ volumes: [{ name: 'ok' }] });
  assert.equal(ok[0].state, 'active');
});

test('卷分区渲染 disabled 卷（徽标 + 共享建议）', () => {
  assert.match(src, /v\.state === 'disabled'/, '必须判断 disabled');
  assert.match(src, /pill-warn/, '必须用警示样式');
  assert.match(src, /volHints\.disabledVolumeTip/, '必须复用共享建议模块（与老 UI 同措辞）');
  assert.match(src, /note\.title = String\(v\.reason/, '原文必须可悬停查看');
});
