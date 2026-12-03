// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// error-status.test.js —— 「HTTP 状态 + 响应体」→ 用户语言（纯函数 + 状态映射）。
//
// 背景（2026-12-03 独立端口部署实测）：vernacular 框架样板体
// （`404 page not found` / `405 method not allowed`）被原样塞进界面，用户既看不懂，
// 也无法判断「地址错了 / 版本太旧 / 功能未启用」。修法有两步，两步都必须锁住：
//   ① `messageFrom` 把样板体归一成 `HTTP <status>`（保留 JSON 的 message/error）；
//   ② `classify` 按 `HTTP <status>` 给出可读结论 + 下一步。

'use strict';

const test = require('node:test');
const assert = require('node:assert');
const core = require('./error-text.js');

test('messageFrom：JSON 体的 message/error 优先', () => {
  assert.strictEqual(core.messageFrom(400, '{"error":"文件不存在"}'), '文件不存在');
  assert.strictEqual(core.messageFrom(500, '{"message":"保存失败"}'), '保存失败');
});

test('messageFrom：框架样板体归一成 HTTP <status>', () => {
  const cases = [
    [404, '404 page not found'],
    [405, '405 method not allowed'],
    [405, 'Method Not Allowed'],
    [404, 'page not found'],
  ];
  for (const [st, txt] of cases) {
    assert.strictEqual(core.messageFrom(st, txt), 'HTTP ' + st, `"${txt}" 应归一`);
  }
});

test('messageFrom：空体也给出 HTTP <status>（不是空串）', () => {
  assert.strictEqual(core.messageFrom(502, ''), 'HTTP 502');
  assert.strictEqual(core.messageFrom(502, '   '), 'HTTP 502');
});

test('messageFrom：服务端手写的中文提示保留原文（不编造）', () => {
  assert.strictEqual(core.messageFrom(400, '文件名不能为空'), '文件名不能为空');
});

test('classify：按状态给出可读结论与 kind', () => {
  const want = {
    // 404 = **接口不存在**（服务端版本/能力问题）⇒ unsupported，不可重试；
    // 与数据层面的 notfound（文件/任务不见了）区分开。
    404: { kind: 'unsupported' },
    405: { kind: 'invalid' },
    501: { kind: 'disabled' },
    503: { kind: 'disabled' },
    500: { kind: 'error' },
  };
  for (const [st, w] of Object.entries(want)) {
    const info = core.classify('HTTP ' + st);
    assert.strictEqual(info.kind, w.kind, `HTTP ${st} 的 kind 应为 ${w.kind}，got ${info.kind}`);
    // 结论必须是中文用户语言（不是把 `HTTP 404` 原样回显）。
    assert.ok(/[\u4e00-\u9fa5]/.test(info.text), `HTTP ${st} 的 text 应为中文，got ${info.text}`);
    assert.ok(info.hint && info.hint.length > 4, `HTTP ${st} 应给出下一步 hint`);
  }
});

test('describe：404 的完整结论包含「未启用」线索（用户能据此判断该查什么）', () => {
  const d = core.describe(new Error(core.messageFrom(404, '404 page not found')), '加载');
  assert.strictEqual(d.kind, 'unsupported');
  assert.strictEqual(core.retryable(d.kind), false, '接口不存在 ⇒ 刷新/重试无济于事，不得给重试');
  assert.ok(d.text.indexOf('不存在') >= 0, `got ${d.text}`);
  assert.ok(d.text.indexOf('未启用') >= 0, `题意：要提示「可能未启用」，got ${d.text}`);
});

test('存储配额（507）：归为 quota，且**不可重试**（重试必然同样失败）', () => {
  const cases = ['存储配额不足', '目标目录配额不足', 'insufficient storage for archive: x'];
  for (const raw of cases) {
    const d = core.describe(new Error(raw), '上传');
    assert.strictEqual(d.kind, 'quota', `"${raw}" 应归为 quota，got ${d.kind}`);
    assert.ok(/[\u4e00-\u9fa5]/.test(d.text), `"${raw}" 的文案应为中文`);
    assert.ok(d.text.indexOf('配额') >= 0, `"${raw}" 的文案应点明配额，got ${d.text}`);
    assert.ok(d.text.indexOf('清理') >= 0 || d.text.indexOf('扩容') >= 0,
      `"${raw}" 应告诉用户下一步（清理/扩容），got ${d.text}`);
    assert.strictEqual(core.retryable(d.kind), false, '配额类不得给「重试」');
  }
});

test('不可重试的 kind 清单（回归：别把 quota 漏掉）', () => {
  for (const k of ['disabled', 'auth', 'invalid', 'quota', 'unsupported']) {
    assert.strictEqual(core.retryable(k), false, `${k} 不应可重试`);
  }
  for (const k of ['error', 'notfound', 'ratelimit']) {
    assert.strictEqual(core.retryable(k), true, `${k} 应可重试`);
  }
});

test('写路径冲突（409）：文案必须指明下一步，且不可重试', () => {
  const cases = {
    目标路径已存在: 'invalid',
    目标路径已被同名文件占用: 'invalid',
  };
  for (const [raw, kind] of Object.entries(cases)) {
    const d = core.describe(new Error(raw), '重命名');
    assert.strictEqual(d.kind, kind, `"${raw}" 应归为 ${kind}`);
    assert.ok(d.text.length > 0 && d.text.indexOf(' —— ') > 0,
      `"${raw}" 应给出「结论 —— 下一步」，got ${d.text}`);
    assert.strictEqual(core.retryable(d.kind), false, `"${raw}" 不应可重试（重试必然同样冲突）`);
  }
});

test('源文件不存在：归为 notfound 且可重试（刷新后可能就有了）', () => {
  const d = core.describe(new Error('源文件不存在'), '重命名');
  assert.strictEqual(d.kind, 'notfound');
  assert.strictEqual(core.retryable(d.kind), true);
});

test('502（外部存储不可达）：可重试（链路恢复后同样的请求会成功）', () => {
  const d = core.describe(new Error(core.messageFrom(502, '502 Bad Gateway')), '上传');
  assert.strictEqual(d.kind, 'error');
  assert.ok(d.text.indexOf('不可达') >= 0, `文案应点明不可达，got ${d.text}`);
  assert.strictEqual(core.retryable(d.kind), true, '后端不可达属可恢复故障，应允许重试');
});
