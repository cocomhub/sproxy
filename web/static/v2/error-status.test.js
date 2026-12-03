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
    404: { kind: 'notfound' },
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
  assert.strictEqual(d.kind, 'notfound');
  assert.ok(d.text.indexOf('不存在') >= 0, `got ${d.text}`);
  assert.ok(d.text.indexOf('未启用') >= 0, `题意：要提示「可能未启用」，got ${d.text}`);
});
