// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// transfer_banner_delegate.test.js 锁定「transfer 页的状态横幅走唯一实现」。
//
// 2026-12-09 片 4：单个任务表迁到传输页但引擎在 console.js ⇒ 本页的「任务」横幅随 setState
// 一并移除（那处横幅改由 console 的任务表负责）；现存三处是 任务组 / 同步 / 同步冲突。
//
// 缺陷（2026-12-05）：`setState` / `setGroupState` / `setSyncState` 三处各自手写
// `className = 'banner' + ...` ⇒（a）读屏拿不到 aria-live 播报；（b）没有「重试」入口；
// （c）`kind:'error'` 在 v2banner 里被当成中性样式（两套语义漂移）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'transfer.js'), 'utf8');

test('三处状态横幅都委托唯一实现（bind，参数顺序只有一种）', () => {
  // 2026-12-13 收敛：从「各自调 v2banner.show」改为「`bind` 固定目标」——
  // 视图里再出现 `v2banner.show(` 就是又抄一遍「查元素 + 造 opts」。
  for (const [fn, banner] of [['setGroupState', 'groupBanner'], ['setSyncState', 'syncBanner'], ['setConflictState', 'conflictBanner']]) {
    const i = src.indexOf('function ' + fn + '(');
    assert.ok(i > 0, '找不到 ' + fn);
    const body = src.slice(i, i + 1400);
    assert.ok(body.includes(banner + '('), fn + ' 必须走 ' + banner + '（否则没有 aria-live/重试）');
  }
  assert.ok(!src.includes('v2banner.show('), '视图不得直接调 v2banner.show(');
  for (const box of ['v2-grp-state', 'v2-sync-state', 'v2-cf-state']) {
    assert.ok(src.includes("window.v2banner.bind('" + box + "')"), '缺 bind 目标 ' + box);
  }
});

test('加载失败的横幅带「重试」回调（指向对应的加载函数）', () => {
  const pairs = [
    ['setGroupState', 'loadGroups(false)'],
    ['setSyncState', 'loadSyncs()'],
    ['setConflictState', 'loadConflicts()'],
  ];
  for (const [fn, call] of pairs) {
    const i = src.indexOf('function ' + fn + '(');
    const body = src.slice(i, i + 1400);
    assert.ok(body.includes('retry: kind === \'error\' ? function () { ' + call + '; } : null'),
      fn + ' 的失败态必须带重试回调 ' + call);
  }
});
