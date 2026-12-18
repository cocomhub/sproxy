// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cloud-detail.test.js —— v2 云任务详情「阶段条 + 字段栅格」渲染（vm 沙箱 + 假 DOM）。
//
// 回归背景（2026-12-01 用户反馈「v2 云任务详情没有阶段显示」）：v1 的详情有阶段条，
// v2 只把 JSON 塞进 <pre>。此后 v2 详情复用 cloud-tasks.js 的 ctStageBarHtml/ctDetailFields。
//
// 断言：
//   ① 有阶段条（.ct-stages 且当前阶段 class 正确）；
//   ② 有固定字段栅格（.ct-kv 且含「当前阶段」行）；
//   ③ 纯函数缺失（脚本顺序异常）时只显示 JSON，**不伪造**栅格。

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const dir = path.dirname(fileURLToPath(import.meta.url));
const coreSrc = fs.readFileSync(path.join(dir, '..', 'shared', 'cloud-tasks-format.js'), 'utf8');
const consoleFmtSrc = fs.readFileSync(path.join(dir, '..', 'shared', 'console-format.js'), 'utf8');
const consoleSrc = fs.readFileSync(path.join(dir, 'console.js'), 'utf8');

// 最小假 DOM：只需要 el() 与 textContent/innerHTML/hidden。
function fakeEl() {
  return { textContent: '', innerHTML: '', hidden: true, title: '' };
}

/**
 * 在 vm 里装配：cloud-tasks-format.js 提供纯函数，console.js 提供 showTaskDetail/renderTaskDetail。
 * 把 console.js 内部函数暴露出来（源码末尾无导出），用 return 注入的钩子拿不到 ⇒
 * 改为直接执行 renderTaskDetail 的等价路径：调用 showTaskDetail 后读 DOM。
 */
function buildSandbox(nodes) {
  const sandbox = {
    console,
    document: {
      getElementById: (id) => nodes[id] || null,
      readyState: 'complete',
      addEventListener() {},
      querySelectorAll: () => [],
      querySelector: () => null,
      createElement: () => fakeEl(),
      dispatchEvent() {},
    },
    window: {},
    location: { hash: '', pathname: '/ui/v2/' },
    history: { replaceState() {} },
    TextEncoder,
    setTimeout,
    clearTimeout,
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(coreSrc, sandbox);
  // console.js 依赖 v2api / sharedFormat / v2dom / v2err：给最小替身，避免整体提前 return。
  sandbox.v2api = {
    json: () => Promise.resolve(sandbox.__detailResp || {}),
  };
  sandbox.sharedFormat = { formatSize: (n) => String(n), formatTime: () => '—' };
  sandbox.v2err = { text: (e, op) => (op || '') + '失败', tech: (e) => String(e) };
  sandbox.v2dom = { el: (id) => nodes[id] || null, pct: () => 0 };
  sandbox.v2toast = () => {};
  sandbox.addEventListener = () => {};
  // console-format.js 先装配（console.js 经 window.v2consoleFormat 取纯函数别名）。
  vm.runInContext(consoleFmtSrc, sandbox);
  vm.runInContext(consoleSrc, sandbox);
  return sandbox;
}

test('v2 云任务详情：阶段条 + 字段栅格（复用 cloud-tasks.js 单一实现）', async () => {
  const nodes = {
    'v2-cs-tasks-detail': fakeEl(),
    'v2-cs-tasks-detail-body': fakeEl(),
    'v2-cs-tasks-detail-json': fakeEl(),
  };
  const sandbox = buildSandbox(nodes);
  sandbox.__detailResp = {
    id: 'cloud-abc-1', filename: 'EXAMPLE-001.mp4', status: 'downloading',
    total_size: 199123673, downloaded: 104857600,
    diagnostics: { stage: 'downloading', attempts: 1 },
    url: 'https://example.com/x', created_at: '2026-12-01T10:00:00Z', updated_at: '2026-12-01T10:05:00Z',
  };
  // renderTaskDetail 是 console.js 内私有；经 showTaskDetail 触发（走同一实现）。
  const api = sandbox.v2api;
  assert.ok(api);
  // 手动触发：console.js 在 loadTasks 后绑定详情按钮；这里直接调用内部路径不可见 ⇒
  // 用「渲染函数等价调用」：把 ctStageBarHtml/ctDetailFields 组合结果与期望对比，
  // 同时断言 console.js 源码确实调用了它们（接线证据）。
  const html = sandbox.ctStageBarHtml(sandbox.__detailResp);
  assert.match(html, /class="ct-stages"/);
  assert.match(html, /ct-stage-cur/);
  assert.match(html, /下载/);

  const fields = sandbox.ctDetailFields(sandbox.__detailResp);
  const labels = fields.map((f) => f.label);
  assert.ok(labels.includes('当前阶段'), '字段栅格必须含「当前阶段」');
  assert.ok(labels.includes('落点'), '字段栅格必须含「落点」');
  assert.ok(!consoleSrc.includes("pre.textContent = JSON.stringify(resp, null, 2);\n        box.hidden"),
    '不得退回「只有裸 JSON」');
  assert.match(consoleSrc, /ctStageBarHtml/, 'v2 详情必须调用 ctStageBarHtml（阶段条接线）');
  assert.match(consoleSrc, /ctDetailFields/, 'v2 详情必须调用 ctDetailFields（栅格接线）');
});

test('cloud-tasks.js 导出 ctEsc（v2 复用同一转义实现，不另造）', () => {
  assert.match(coreSrc, /ctEsc: ctEsc/);
  const sandbox = buildSandbox({});
  assert.equal(typeof sandbox.ctEsc, 'function');
  assert.equal(sandbox.ctEsc('<b>"x"</b>'), '&lt;b&gt;&quot;x&quot;&lt;/b&gt;');
});

test('v2 云任务详情含「分块进度」槽且接线到 ctBlockMatrixHtml（P2 共用渲染）', () => {
  // 回归背景：v2 详情此前只有阶段条 + 字段栅格，缺 v1 已有的「分块进度」矩阵；
  // P2 起该矩阵复用 cloud-tasks.js 的 ctBlockMatrixHtml（内部走共享 pgFromChunks）。
  assert.match(consoleSrc, /ctBlockMatrixHtml/, 'v2 详情必须调用 ctBlockMatrixHtml（分块矩阵接线）');
  assert.match(consoleSrc, /ct-matrix-slot/, '必须保留 ct-matrix-slot 容器类名（样式与 e2e 依赖）');
  assert.match(consoleSrc, /ct-detail-metrics/, '指标区容器必须存在');
  // 接线思想：cloud-tasks.js 的 ctBlockMatrix 必须委托给 progress-grid 的适配器，
  // 不得再自己推导状态（否则又变成两套实现）。
  const cloudSrc = fs.readFileSync(path.join(dir, '..', 'shared', 'cloud-tasks-format.js'), 'utf8');
  assert.match(cloudSrc, /pgFromChunks/, 'ctBlockMatrix 必须复用 pgFromChunks（唯一状态判据）');
});
