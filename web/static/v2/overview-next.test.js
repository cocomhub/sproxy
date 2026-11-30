// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { nextSteps, candidates, normalizeState } = require('./overview-next.js');

test('空数据集（新装用户）：必须给出可执行的下一步（≥3 条，且都带 target）', () => {
  const steps = nextSteps({ volumes: 1, files: 0 });
  assert.ok(steps.length >= 3, `应至少 3 条，得到 ${steps.length}`);
  for (const s of steps) {
    assert.ok(s.target && s.target.startsWith('#/'), `每条建议都必须可导航：${JSON.stringify(s)}`);
    assert.ok(s.label && s.hint, 'label 与 hint 都不能为空（空 label 用户不知道点它做什么）');
  }
  // 空数据集的头两条应当是"上传第一个文件"和"接入客户端"这类引导
  const kinds = steps.map((s) => s.kind);
  assert.ok(kinds.includes('upload-first-file'), `空数据集应引导上传，得到 ${kinds}`);
});

test('无卷比无文件更"卡住"：创建卷排在前面', () => {
  const kinds = candidates({ volumes: 0, files: 0 }).map((s) => s.kind);
  assert.ok(kinds.indexOf('create-volume') < kinds.indexOf('upload-first-file'),
    `创建卷应排在传文件之前，得到 ${kinds}`);
});

test('失败任务/待处理事项优先级最高（越紧急越前）', () => {
  const kinds = candidates({ volumes: 1, files: 10, failedTasks: 2, issues: 3 }).map((s) => s.kind);
  assert.strictEqual(kinds[0], 'failed-tasks', `失败任务应排第一，得到 ${kinds}`);
  assert.strictEqual(kinds[1], 'issues', `事项应排第二，得到 ${kinds}`);
});

test('健康状态不产生"虚假建议"：有文件、有分享、无失败 ⇒ 不出现在前 3', () => {
  const kinds = nextSteps({ volumes: 1, files: 100, shares: 3, failedTasks: 0, issues: 0 }, 3).map((s) => s.kind);
  assert.ok(!kinds.includes('create-volume'));
  assert.ok(!kinds.includes('upload-first-file'));
  assert.ok(!kinds.includes('failed-tasks'));
});

test('limit：默认 3 条；非法 limit 也回落到 3；candidates 返回全量便于排查', () => {
  assert.strictEqual(nextSteps({ volumes: 0, files: 0, failedTasks: 1, issues: 1, trash: 1 }).length, 3);
  assert.strictEqual(nextSteps({ volumes: 0, files: 0 }, 0).length, 3, 'limit<=0 回落到默认 3');
  assert.strictEqual(nextSteps({ volumes: 0, files: 0 }, 'x').length, 3, '非数字 limit 回落到 3');
  assert.ok(candidates({ volumes: 0, files: 0, failedTasks: 1, issues: 1, trash: 1 }).length > 3,
    'candidates 应返回全量（便于测试/诊断）');
});

test('normalizeState：缺字段/非法值一律按 0，不抛错（避免概览因脏数据空白）', () => {
  const s = normalizeState(undefined);
  assert.deepStrictEqual(s, { volumes: 0, files: 0, failedTasks: 0, issues: 0, shares: 0, trash: 0 });
  const bad = normalizeState({ volumes: -5, files: 'abc', failedTasks: null, issues: NaN });
  assert.strictEqual(bad.volumes, 0);
  assert.strictEqual(bad.files, 0);
  assert.strictEqual(bad.failedTasks, 0);
  assert.strictEqual(bad.issues, 0);
});

test('回收站有内容才提示清理（健康状态不刷无关建议）', () => {
  assert.ok(!candidates({ volumes: 1, files: 5, shares: 1, trash: 0 }).some((s) => s.kind === 'empty-trash'));
  assert.ok(candidates({ volumes: 1, files: 5, shares: 1, trash: 2 }).some((s) => s.kind === 'empty-trash'));
});
