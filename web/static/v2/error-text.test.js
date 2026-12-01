// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// error-text.js 纯逻辑单测（node --test）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const err = require('./error-text.js');

test('classify：能力未启用按 disabled（不是"失败"）', () => {
  const a = err.classify('sync not configured');
  assert.strictEqual(a.kind, 'disabled');
  assert.strictEqual(a.text, '未启用同步任务');
  assert.match(a.hint, /配置 sync/);
  // 技术原文必须保留（放 title），不丢排障线索。
  assert.strictEqual(a.tech, 'sync not configured');

  assert.strictEqual(err.classify('sync conflicts not configured').kind, 'disabled');
  assert.strictEqual(err.classify('semantic search not configured').kind, 'disabled');
});

test('classify：常见入参错误给可执行文案', () => {
  assert.strictEqual(err.classify('urls is required').text, '请至少填写一个下载链接');
  assert.strictEqual(err.classify('filename 不能为空').text, '文件名不能为空');
  assert.strictEqual(err.classify('mode 非法（merge|replace|delete）').kind, 'invalid');
});

test('classify：鉴权 / 不存在 / 限流分别归类', () => {
  assert.strictEqual(err.classify('401 unauthorized').kind, 'auth');
  assert.strictEqual(err.classify('审计读面仅限管理员').kind, 'auth');
  assert.strictEqual(err.classify('task not found').kind, 'notfound');
  assert.strictEqual(err.classify('rate limit exceeded').kind, 'ratelimit');
  assert.strictEqual(err.classify('429 too many requests').kind, 'ratelimit');
});

test('classify：未知错误正文只说失败，原文只进 tech（不糊英文到页面）', () => {
  const a = err.classify('weird backend exploded', '删除');
  assert.strictEqual(a.kind, 'error');
  // 用户面不出现服务端英文原文（2026-11-30 定稿：原文只在 title/诊断里）。
  assert.strictEqual(a.text, '删除失败');
  assert.strictEqual(a.tech, 'weird backend exploded');

  const b = err.classify('weird backend exploded');
  assert.strictEqual(b.text, '操作失败');

  const c = err.classify('');
  assert.strictEqual(c.text, '操作失败');
  assert.strictEqual(c.tech, '');
});

test('classify：值里的引号与换行被归一（服务端 fmt 输出常带）', () => {
  const a = err.classify('卷名已被占用:   "示例卷"\n');
  assert.strictEqual(a.kind, 'invalid');
  assert.strictEqual(a.text, '卷名已被占用');
});

test('retryable：disabled / auth / invalid 重试无意义', () => {
  assert.strictEqual(err.retryable('disabled'), false);
  assert.strictEqual(err.retryable('auth'), false);
  assert.strictEqual(err.retryable('invalid'), false);
  assert.strictEqual(err.retryable('error'), true);
  assert.strictEqual(err.retryable('notfound'), true);
  assert.strictEqual(err.retryable('ratelimit'), true);
});

test('format：有 hint 时拼接，hint 在前导文案之后', () => {
  assert.strictEqual(err.format({ text: '未启用同步任务', hint: '' }), '未启用同步任务');
  assert.strictEqual(
    err.format({ text: '未启用同步任务', hint: '配置 sync 后可用。' }),
    '未启用同步任务 —— 配置 sync 后可用。');
  assert.strictEqual(err.format(null), '');
});

test('classify：形态分类保留操作名（否则用户不知道是哪次操作没成）', () => {
  const a = err.classify('待处理事项未装配', '扫描');
  assert.strictEqual(a.kind, 'disabled');
  assert.strictEqual(a.text, '扫描：该功能在当前服务端未启用');
  // 不保留操作名时只说能力未启用。
  assert.strictEqual(err.classify('待处理事项未装配').text, '该功能在当前服务端未启用');
  // 完全未知的错误走「操作失败」兜底（带操作名，不带原文）。
  assert.strictEqual(err.classify('backend 500', '加载').text, '加载失败');
});

test('describe：一行式入口返回 text/tech/retryable/kind', () => {
  const a = err.describe(new Error('sync not configured'), '同步任务加载');
  assert.strictEqual(a.kind, 'disabled');
  assert.match(a.text, /未启用同步任务/);
  assert.strictEqual(a.tech, 'sync not configured');
  assert.strictEqual(a.retryable, false);

  // 字符串 / null 都接受（catch 里可能拿到非 Error）。
  assert.strictEqual(err.describe('task not found').kind, 'notfound');
  assert.strictEqual(err.describe(null).kind, 'error');
  assert.strictEqual(err.describe(null).text, '操作失败');
});

test('classify：服务端已中文化的消息直接展示（不吞成"操作失败"）', () => {
  // 实测踩到：cache purge 的 409 返回「清空缓存失败（池正在重建）」，被我们压成
  // 「清空缓存失败」⇒ 用户看不到「池正在重建」这个关键原因。
  const a = err.classify('清空缓存失败（池正在重建）', '清空缓存');
  assert.strictEqual(a.kind, 'error');
  // 服务端消息已含操作名 ⇒ 不重复加前缀（避免「清空缓存失败：清空缓存失败…」）。
  assert.strictEqual(a.text, '清空缓存失败（池正在重建）');
  assert.strictEqual(a.tech, '清空缓存失败（池正在重建）');

  // 纯英文开发者短语仍只进 tech。
  const b = err.classify('backend exploded', '清空缓存');
  assert.strictEqual(b.text, '清空缓存失败');
  assert.strictEqual(b.tech, 'backend exploded');
});
