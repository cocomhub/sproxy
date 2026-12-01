// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// copy.js 单测（node --test）。用桩替换 navigator / window 以覆盖四种结局。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const copy = require('./copy.js');
const util = require('./util.js');

/** 安装最小桩：window.v2toast 收集提示，navigator.clipboard 可控。 */
function withEnv(fn) {
  const toasts = [];
  const toast = (kind, msg) => toasts.push([kind, msg]);
  global.window = { v2toast: toast };
  util.reset();
  util.configure({ toast: toast });
  copy.setUtil(util);
  const ok = { writeText: (t) => { ok.last = t; return Promise.resolve(); } };
  const fail = { writeText: () => Promise.reject(new Error('denied')) };
  // Node 24 的 global.navigator 只有 getter ⇒ 用 defineProperty 覆盖，测完还原。
  const prev = Object.getOwnPropertyDescriptor(global, 'navigator');
  const setNav = (v) => Object.defineProperty(global, 'navigator', { value: v, configurable: true, writable: true });
  setNav({ clipboard: ok });
  return Promise.resolve()
    .then(() => { fn.__setNav = setNav; return fn({ toasts, ok, fail, setNav }); })
    .finally(() => {
      delete global.window;
      if (prev) { Object.defineProperty(global, 'navigator', prev); }
    });
}

test('text：成功复制并提示', async () => {
  await withEnv(async ({ toasts, ok }) => {
    const r = await copy.text('hello');
    assert.strictEqual(r, true);
    assert.strictEqual(ok.last, 'hello');
    assert.deepStrictEqual(toasts.at(-1), ['ok', '已复制']);
  });
});

test('text：空内容不复制，给明确提示', async () => {
  await withEnv(async ({ toasts, ok }) => {
    ok.last = undefined;
    const r = await copy.text('');
    assert.strictEqual(r, false);
    assert.strictEqual(ok.last, undefined, '空内容不应调用剪贴板');
    assert.match(toasts.at(-1)[1], /没有可复制/);
  });
});

test('text：无 clipboard API 时说明原因（http/老浏览器）', async () => {
  await withEnv(async ({ toasts, setNav }) => {
    setNav({});
    const r = await copy.text('x');
    assert.strictEqual(r, false);
    assert.match(toasts.at(-1)[1], /不允许访问剪贴板/);
  });
});

test('text：被拒时提示失败原因（不静默）', async () => {
  await withEnv(async ({ toasts, fail, setNav }) => {
    setNav({ clipboard: fail });
    const r = await copy.text('x');
    assert.strictEqual(r, false);
    assert.strictEqual(toasts.at(-1)[0], 'warn');
    assert.match(toasts.at(-1)[1], /复制失败.*denied/);
  });
});

test('text：silent 不弹提示', async () => {
  await withEnv(async ({ toasts }) => {
    await copy.text('x', { silent: true });
    assert.deepStrictEqual(toasts, []);
  });
});

test('diagnostic：含操作/用户文案/技术原文/附加字段/时间', async () => {
  await withEnv(async () => {
    // 未装配 v2errorText ⇒ 走兜底（text/tech 都取原文）。
    const txt = copy.diagnostic(new Error('sync not configured'), '同步任务加载', {
      extra: { 文件名: 'a.bin', 卷: 'v1', 空字段: '' }
    });
    assert.match(txt, /操作: 同步任务加载/);
    assert.match(txt, /技术原文: sync not configured/);
    assert.match(txt, /文件名: a\.bin/);
    assert.match(txt, /卷: v1/);
    assert.ok(!txt.includes('空字段'), '空值字段不应出现（避免噪声）');
    assert.match(txt, /时间: \d{4}-\d{2}-\d{2}T/);
  });
});

test('diagnostic：装配 v2errorText 时用映射后的用户语言', async () => {
  await withEnv(async () => {
    util.configure({ err: { info: () => ({ text: '未启用同步任务', tech: 'sync not configured', kind: 'disabled' }) } });
    try {
      const txt = copy.diagnostic(new Error('sync not configured'), '加载');
      assert.match(txt, /用户可见: 未启用同步任务/);
      assert.match(txt, /分类: disabled/);
    } finally {
      util.reset();
      copy.setUtil(util);
    }
  });
});

test('copyDiagnostic：复制的是诊断文本而非原文', async () => {
  await withEnv(async ({ ok }) => {
    await copy.copyDiagnostic(new Error('boom'), '删除', { extra: { 文件: 'x.txt' } });
    assert.match(ok.last, /操作: 删除/);
    assert.match(ok.last, /技术原文: boom/);
    assert.match(ok.last, /文件: x\.txt/);
  });
});

test('门禁：视图不得裸调 navigator.clipboard（必须走 v2copy）', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const dir = __dirname;
  const bad = [];
  for (const n of fs.readdirSync(dir)) {
    if (!n.endsWith('.js') || n.endsWith('.test.js') || n === 'copy.js') { continue; }
    const src = fs.readFileSync(path.join(dir, n), 'utf8');
    if (src.includes('navigator.clipboard')) { bad.push(n); }
  }
  assert.deepStrictEqual(bad, [],
    '剪贴板访问必须走 v2/copy.js（其余位置缺少「不支持/被拒」分支，点了没反应）：' + bad.join(', '));
});
