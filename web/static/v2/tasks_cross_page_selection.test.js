// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// tasks_cross_page_selection.test.js —— 任务选择必须**跨页保留**并可见。
//
// 缺陷（2026-12-06，人工使用体验）：分页上移到服务端后，此前每次 loadTasks 都清空选择 ——
// 用户勾几项、翻页看其余任务，选择就静默消失；批量操作少作用于几条（危险且无提示）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');

test('loadTasks 不得清空选择（跨页保留）', () => {
  const i = src.indexOf('function loadTasks(');
  const body = src.slice(i, i + 2200);
  assert.ok(body.indexOf('tasks.selected = Object.create(null)') === -1,
    '翻页/刷新不得清空选择（只有显式「清空选择」与筛选变更才清）');
});

test('选择存「id → 状态」，批量动作能拿到跨页对象', () => {
  assert.match(src, /tasks\.selected\[t\.id\] = t\.status/, '必须记录状态（跨页无法从行上读）');
  assert.match(src, /function resolveSelectedTasks\(/, '批量动作前必须能补取跨页对象');
  assert.match(src, /return api\.json\('GET', '\/api\/cloud\/tasks\?limit=0'\)/, '缺页时补一次全量');
  assert.match(src, /return resolveSelectedTasks\(\)\.then/, 'batchTasks 必须基于解析后的对象');
});

test('选择条可见且可清空；筛选变更显式清空并提示', () => {
  assert.match(src, /var selTxt = n > 0 \? \('已选 ' \+ n \+ ' 项'\) : '';/, '必须显示已选数量');
  assert.match(src, /window\.v2i18n\.tp\(selTxt\)/, '已选用数字模板翻译（英文模式不得残留中文）');
  assert.match(src, /'v2-cs-tasks-sel-clear'/, '必须有「清空选择」入口');
  assert.match(src, /'筛选已变更，已清空所选'/, '筛选变更必须显式告知（静默清空会让人误判作用范围）');
});
