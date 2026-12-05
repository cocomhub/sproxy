// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console_error_retry.test.js 锁定「控制台各分区错误横幅都带重试」。
//
// 能力在 #1736 就有了（banner.show 的 opts.retry），但只有少数调用点接线 —— 控制台 7 处错误横幅
// 里此前只有 1 处带重试（2026-12-05 扫描：剩下 6 处用户只能切走再切回）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('banner 兼容 opts（含 opts.boxId），并透传 retry 给 v2banner', () => {
  assert.match(src, /var opts = \(boxId && typeof boxId === 'object'\) \? boxId : \{\};/, '第 4 参兼容 opts');
  assert.match(src, /opts\.boxId \|\| 'v2-cs-state'/, 'opts.boxId 必须生效（分区就地显示）');
  assert.match(src, /retry: opts\.retry/, 'retry 必须透传');
});

test('关键错误横幅都带重试回调', () => {
  const need = [
    ["云端任务加载", 'loadTasks()'],
    ["待处理事项加载", 'loadIssues()'],
    ["统计加载", 'load()'],
    ["卷加载", 'load()'],
    ["扫描", 'triggerScan'],
  ];
  for (const [label, call] of need) {
    const i = src.indexOf("'" + label + "'");
    assert.ok(i > 0, '找不到「' + label + '」横幅');
    const around = src.slice(i, i + 260);
    assert.ok(around.includes('retry:'), '「' + label + '」必须带 retry');
    assert.ok(around.includes(call), '「' + label + '」的 retry 应指向 ' + call);
  }
});

test('分区横幅必须保留自己的目标容器（不得退化成概览横幅）', () => {
  assert.match(src, /boxId: 'v2-cs-tasks-state', retry:/, '云端任务分区就地显示');
  assert.match(src, /boxId: 'v2-cs-issues-state', retry:/, '待处理事项分区就地显示');
});
