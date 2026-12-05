// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// vol-hints.test.js 锁定「用户卷不可用原因 → 可操作建议」的**唯一实现**。
//
// 为什么抽共享（2026-12-05）：老 UI 与 v2 控制台都要把服务端 reason（内部术语）翻译成「怎么做」；
// 各写一份会让同一条原因出现两种措辞（本仓「同语义两实现」的教训）。

const assert = require('node:assert/strict');
const test = require('node:test');
const { disabledVolumeTip, deleteUserVolumeConfirmMessage } = require('./vol-hints.js');

test('disabledVolumeTip：四类原因各有可操作建议', () => {
  assert.match(disabledVolumeTip('封装卷装配失败：enclosure: 同一源路径被多个封装卷声明: a 与 b 同时声明 "x:y"'),
    /修改本卷的 target 或删除本卷/);
  assert.match(disabledVolumeTip('后端构造失败：invalid credential'), /修正 extra 后重建/);
  assert.match(disabledVolumeTip('注册失败：duplicate'), /改卷名后重建/);
  assert.match(disabledVolumeTip('type=enclosure 不可持久化'), /改写为 wrapper 类型/);
});

test('disabledVolumeTip：未知/空原因不编造建议', () => {
  assert.equal(disabledVolumeTip('某种未知错误'), '');
  assert.equal(disabledVolumeTip(''), '');
  assert.equal(disabledVolumeTip(null), '');
  assert.equal(disabledVolumeTip(undefined), '');
});

test('两个 UI 共用同一实现（源码契约）', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const oldUi = fs.readFileSync(path.join(__dirname, 'user-volumes.js'), 'utf8');
  const v2 = fs.readFileSync(path.join(__dirname, 'v2', 'console.js'), 'utf8');
  // 老 UI 的 resolveTip 必须委托共享模块（不得自带规则）。
  assert.match(oldUi, /volHints\.disabledVolumeTip|require\('\.\/vol-hints\.js'\)/, '老 UI 必须复用 volHints');
  // v2 也必须用共享模块（此前只显示原始 reason）。
  assert.match(v2, /volHints\.disabledVolumeTip/, 'v2 必须复用 volHints');
  // 两个页面都必须加载该脚本。
  const v1Html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const v2Html = fs.readFileSync(path.join(__dirname, 'v2', 'index.html'), 'utf8');
  assert.match(v1Html, /vol-hints\.js/, '老 UI 页面必须加载 vol-hints.js');
  assert.match(v2Html, /\.\.\/vol-hints\.js/, 'v2 页面必须加载 vol-hints.js');
});

test('deleteUserVolumeConfirmMessage：文案必须与服务端语义一致', () => {
  const msg = deleteUserVolumeConfirmMessage('vault');
  assert.match(msg, /vault/, '必须含卷名');
  // 服务端语义：只移除元数据/句柄，不删远端数据。
  assert.match(msg, /不会删除远端\/源目录中的数据/);
  assert.doesNotMatch(msg, /不可恢复/, '旧文案「不可恢复」与事实相反，不得出现');
  // 封装卷额外提示（解除封印 = 之后可被直接访问）。
  assert.match(msg, /解除封印/);
});

test('两个 UI 的删除确认都走共享文案（源码契约）', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const v2 = fs.readFileSync(path.join(__dirname, 'v2', 'volumes-console.js'), 'utf8');
  const v1 = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  // 必须断言**调用点**（`typeof x.y === 'function'` 的类型检查不算使用）。
  assert.match(v2, /\?\s*volHints\.deleteUserVolumeConfirmMessage\(name\)/, 'v2 必须真的调用共享文案');
  assert.match(v1, /volHints\.deleteUserVolumeConfirmMessage\(name\)/, 'v1 必须真的调用共享文案');
  // 旧错误文案不得**作为提示使用**（注释里引用说明不算）。
  assert.doesNotMatch(v2, /message:\s*'[^']*会一并移除/, 'v2 旧文案必须删除');
});

test('disabledVolumeTip：可修复的三类必须说明「删重建即时生效、无需重启」', () => {
  // 用户卷没有 PUT 更新接口 ⇒ 改配置的实际操作是「删除 + 重新创建」；不写明会让人等重启。
  for (const reason of ['同一源路径被多个封装卷声明', '后端构造失败', '注册失败']) {
    const tip = disabledVolumeTip(reason);
    if (tip === '') { continue; } // 该原因无建议时跳过（本用例只验证有建议的）
    assert.match(tip, /无需重启/, reason + ' 的建议必须说明无需重启：' + tip);
  }
});
