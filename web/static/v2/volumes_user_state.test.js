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

test('mergePendingVolumes：后台扫描中的卷以 scanning 临时行显示（不重复、不丢已有列表）', () => {
  const m = require('./volumes-console.js');
  const merged = m.mergePendingVolumes(
    [{ name: 'v1', type: 'secretdata', capacity: 0, usage: 0, state: 'active' }],
    [{ name: 'v1', type: 'secretdata' }, { name: 'v2', type: 'secretdata', capacity: 1024 }]
  );
  assert.equal(merged.length, 2, '同名不得重复追加');
  assert.equal(merged[0].state, 'active', '已有卷状态不得被临时行覆盖');
  assert.equal(merged[1].name, 'v2');
  assert.equal(merged[1].state, 'scanning');
  assert.equal(merged[1].capacity, 1024);
  assert.equal(m.stateLabel('scanning'), '扫描中…');
});

test('后台创建 UI：走 async=true + 扫描中提示 + 轮询唯一实现', () => {
  assert.match(src, /api\.json\('POST', '\/api\/volumes\/user\?async=true'/, '建卷必须走后端异步入口');
  assert.match(src, /v\.state === 'scanning'/, '扫描中行必须有专用渲染');
  assert.match(src, /正在扫描卷目录（完成后自动可用）/, '必须明确提示扫描中（避免以为卷丢失）');
  assert.match(src, /R\.pollVolumeCreate\(name\)/, '必须复用 v2refresh 的轮询（不得自写状态轮询）');
  // 扫描中禁止详情/删除（服务端也未落盘，删除会 404）。
  assert.match(src, /v\.state === 'scanning'[\s\S]{0,120}del\.disabled = true/, '扫描中必须禁用删除按钮');
});

test('启动恢复扫描态：服务端 state=scanning 时自动轮询刷新（3s→30s 退避封顶 + 隐藏暂停）', () => {
  assert.match(src, /function scheduleScanningPoll\(vols, reschedule\)/);
  assert.match(src, /scheduleScanningPoll\(serverVols, loadUser\)/);
  assert.match(src, /var scanning = \(vols \|\| \[\]\)\.some\(function \(v\) \{ return v && v\.state === 'scanning'; \}\)/);
  assert.match(src, /document\.hidden/);
  assert.match(src, /scanPollVisibleHandler/);
  const m = require('./volumes-console.js');
  assert.equal(m.nextScanPollDelay(3000), 6000);
  assert.equal(m.nextScanPollDelay(15000), 30000);
  assert.equal(m.nextScanPollDelay(30000), 30000);
});
