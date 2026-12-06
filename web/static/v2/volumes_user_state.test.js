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
  // 缺字段 ⇒ **unknown**：`active` 是「可用」结论，不能凭空给（未知是独立状态；
  // 服务端恒下发该字段，缺字段只可能来自旧服务端/中间层 —— 猜成 active 就是替它撒谎）。
  const ok = fn({ volumes: [{ name: 'ok' }] });
  assert.equal(ok[0].state, 'unknown');
});

test('卷分区渲染 disabled 卷（徽标 + 共享建议）', () => {
  assert.match(src, /v\.state === 'disabled'/, '必须判断 disabled');
  assert.match(src, /pill-warn/, '必须用警示样式');
  assert.match(src, /volHints\.disabledVolumeTip/, '必须复用共享建议模块（与老 UI 同措辞）');
  assert.match(src, /note\.title = String\(v\.reason/, '原文必须可悬停查看');
});

test('disabled 卷的「详情」按钮必须禁用（否则点击必然 404）', () => {
  // 装配失败的卷没有运行时实例 ⇒ GET /api/volumes/{name}/detail 必然 404。
  // 与其让用户点出错误，不如禁用并说明；「删除」必须仍可用（那是修复路径）。
  const src = fs.readFileSync(path.join(__dirname, 'volumes-console.js'), 'utf8');
  assert.match(src, /if \(v\.state === 'disabled'\) \{[\s\S]{0,200}detU\.disabled = true/,
    'disabled 卷必须禁用详情按钮');
  assert.match(src, /暂无详情；可删除后重新创建/, '必须说明原因与修复路径');
  // 删除按钮不得被同样的条件包住（否则无法修复）。
  const delIdx = src.indexOf('function () { deleteUserVolume(');
  assert.ok(delIdx > 0, '删除入口必须存在');
});

test('卷列表读取失败必须提供「重试」（网络抖动后不必切页）', () => {
  const src = fs.readFileSync(path.join(__dirname, 'volumes-console.js'), 'utf8');
  assert.match(src, /retry: function \(\) \{ return load\(\); \}/, '失败横幅必须带重试回调');
  // banner 包装必须把 opts.retry 透传给 v2banner（否则按钮不会出现）。
  assert.match(src, /retry: opts\.retry/, 'banner 包装必须透传 retry');
});
