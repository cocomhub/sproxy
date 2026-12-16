// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// onboarding.test.js：首次引导纯函数（状态推导 / 进度 / 自动弹出边界 / 偏好持久化）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const O = require('./onboarding.js');

function fresh(extra) {
  return Object.assign({
    authenticated: true, hasDefaultVolume: true, configuredVolumeCount: 2,
    userVolumeCount: 0, secretCount: 0, cachePoolCount: 0, hasAnyFile: false
  }, extra || {});
}

test('isFreshWorkspace：仅全新空白工作区为 true（已有用户/自定义卷不打扰）', () => {
  assert.strictEqual(O.isFreshWorkspace(fresh()), true);
  assert.strictEqual(O.isFreshWorkspace(fresh({ authenticated: false })), false);
  assert.strictEqual(O.isFreshWorkspace(fresh({ hasAnyFile: true })), false);
  assert.strictEqual(O.isFreshWorkspace(fresh({ userVolumeCount: 1 })), false);
  assert.strictEqual(O.isFreshWorkspace(fresh({ secretCount: 1 })), false);
  assert.strictEqual(O.isFreshWorkspace(fresh({ cachePoolCount: 1 })), false);
  assert.strictEqual(O.isFreshWorkspace(fresh({ configuredVolumeCount: 3 })), false);
  assert.strictEqual(O.isFreshWorkspace(fresh({ hasDefaultVolume: false })), false);
});

test('computeSteps / progressCounts：必做三项与可选缓存，跳过计入完成', () => {
  let steps = O.computeSteps(fresh(), O.defaultPrefs());
  let c = O.progressCounts(steps);
  assert.deepStrictEqual(c, { requiredDone: 2, requiredTotal: 3, optionalDone: 0, optionalTotal: 1 });
  // 已上传文件 ⇒ verify 完成（storage 已有 default）
  steps = O.computeSteps(fresh({ hasAnyFile: true, cachePoolCount: 2 }), O.defaultPrefs());
  c = O.progressCounts(steps);
  assert.strictEqual(c.requiredDone, 3);
  assert.strictEqual(c.optionalDone, 1);
  assert.strictEqual(O.allRequiredDone(steps), true);
  // 跳过验证/缓存 ⇒ 显式算完成
  steps = O.computeSteps(fresh(), O.normalizePrefs({ skipped: { verify: true, cache: true } }));
  c = O.progressCounts(steps);
  assert.strictEqual(c.requiredDone, 3);
  assert.strictEqual(c.optionalDone, 1);
  assert.strictEqual(c.optionalTotal, 1);
});

test('nextPendingStep：未登录→identity，登录后→storage，全部完成→done（缓存不阻塞）', () => {
  const s = fresh();
  assert.strictEqual(O.nextPendingStep(O.computeSteps(fresh({ authenticated: false }), O.defaultPrefs()), fresh({ authenticated: false })), 'identity');
  assert.strictEqual(O.nextPendingStep(O.computeSteps(s, O.defaultPrefs()), s), 'verify');
  assert.strictEqual(O.defaultStep(s, O.defaultPrefs()), 'storage', '默认先展示存储步骤说明');
  assert.strictEqual(O.defaultStep(fresh({ hasAnyFile: true }), O.defaultPrefs()), 'done');
  const steps = O.computeSteps(s, O.normalizePrefs({ skipped: { verify: true } }));
  assert.strictEqual(O.nextPendingStep(steps, s), 'done');
  const noDefault = fresh({ hasDefaultVolume: false });
  assert.strictEqual(O.nextPendingStep(O.computeSteps(noDefault, O.defaultPrefs()), noDefault), 'storage');
});

test('shouldAutoOpen：fresh 且本浏览器未见过/未关闭/未完成；已有用户永不自动弹', () => {
  assert.strictEqual(O.shouldAutoOpen(fresh(), O.defaultPrefs()), true);
  assert.strictEqual(O.shouldAutoOpen(fresh(), O.normalizePrefs({ seen: true })), false);
  assert.strictEqual(O.shouldAutoOpen(fresh(), O.normalizePrefs({ dismissedAt: 123 })), false);
  assert.strictEqual(O.shouldAutoOpen(fresh(), O.normalizePrefs({ completedAt: 123 })), false);
  assert.strictEqual(O.shouldAutoOpen(fresh({ hasAnyFile: true }), O.defaultPrefs()), false);
  assert.strictEqual(O.shouldAutoOpen(fresh({ configuredVolumeCount: 5 }), O.defaultPrefs()), false);
});

test('readPrefs / writePrefs：损坏 JSON 与 storage 异常降级；skipped 合并保留；按身份隔离', () => {
  const mem = {};
  const storage = {
    getItem(k) { return Object.prototype.hasOwnProperty.call(mem, k) ? mem[k] : null; },
    setItem(k, v) { mem[k] = String(v); }
  };
  assert.deepStrictEqual(O.readPrefs(storage, ''), O.defaultPrefs());
  mem[O.storageKey('ak-a')] = '{broken';
  assert.deepStrictEqual(O.readPrefs(storage, 'ak-a'), O.defaultPrefs());
  let p = O.writePrefs(storage, 'ak-a', { seen: true, skipped: { verify: true } });
  assert.strictEqual(p.seen, true);
  assert.strictEqual(p.skipped.verify, true);
  assert.strictEqual(p.skipped.cache, false);
  p = O.writePrefs(storage, 'ak-a', { skipped: { cache: true } });
  assert.strictEqual(p.skipped.verify, true, '跳过标记应合并保留');
  assert.strictEqual(p.skipped.cache, true);
  assert.strictEqual(O.readPrefs(storage, 'ak-b').skipped.verify, false, '不同身份隔离');
  // storage 抛错时读写不抛
  const bad = { getItem() { throw new Error('denied'); }, setItem() { throw new Error('denied'); } };
  assert.deepStrictEqual(O.readPrefs(bad, 'x'), O.defaultPrefs());
  assert.strictEqual(O.writePrefs(bad, 'x', { seen: true }).seen, true);
});

test('normalizePrefs：类型修正与未知字段丢弃', () => {
  const p = O.normalizePrefs({ seen: 'yes', dismissedAt: -1, completedAt: 'x', pendingVerify: 1, skipped: 'bad', evil: 1 });
  assert.deepStrictEqual(p, O.defaultPrefs());
  assert.strictEqual(O.normalizePrefs(null).seen, false);
});

test('maskAk：只显示前缀/尾段，不泄露完整 AK', () => {
  assert.strictEqual(O.maskAk(''), '—');
  assert.ok(O.maskAk('ak-1234567890abcdef').indexOf('1234567890abcdef') < 0);
  assert.ok(O.maskAk('ak-1234567890abcdef').indexOf('…') >= 0);
});
