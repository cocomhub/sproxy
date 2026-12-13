// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./files-ops.js');

test('validateName：空/点/非法字符/超长', () => {
  assert.strictEqual(m.validateName('').ok, false);
  assert.strictEqual(m.validateName('   ').ok, false);
  assert.strictEqual(m.validateName('.').ok, false);
  assert.strictEqual(m.validateName('..').ok, false);
  assert.strictEqual(m.validateName('a/b').ok, false);
  assert.strictEqual(m.validateName('a\b').ok, false);
  assert.strictEqual(m.validateName('a:b').ok, false);
  assert.strictEqual(m.validateName('a\u0001b').ok, false);
  assert.strictEqual(m.validateName('x'.repeat(256)).ok, false);
});

test('validateName：合法名称 trim 后返回', () => {
  assert.deepStrictEqual(m.validateName('  目录 A  '), { ok: true, name: '目录 A' });
  assert.deepStrictEqual(m.validateName('EXAMPLE-001.mp4'), { ok: true, name: 'EXAMPLE-001.mp4' });
});

test('uploadHeaders：与服务端 /upload 契约一致', () => {
  const h = m.uploadHeaders('jav/a.mp4', 'abc123', 1700000000000);
  assert.strictEqual(h['X-File-Checksum'], 'abc123');
  assert.strictEqual(h['X-File-Path'], 'jav/a.mp4');
  assert.strictEqual(h['X-File-MTime'], String(1700000000000 * 1e6));
});

test('checksumHeader：缺失时传空串（目录）', () => {
  assert.deepStrictEqual(m.checksumHeader('abc'), { 'X-File-Checksum': 'abc' });
  assert.deepStrictEqual(m.checksumHeader(''), { 'X-File-Checksum': '' });
  assert.deepStrictEqual(m.checksumHeader(undefined), { 'X-File-Checksum': '' });
});

test('selectedPaths：去重保序、过滤空值', () => {
  assert.deepStrictEqual(m.selectedPaths(['b', '', 'a', 'b', null]), ['b', 'a']);
  assert.deepStrictEqual(m.selectedPaths(null), []);
});

test('validateRelativePath：允许 a/b/new、拒绝 .. 与空段', () => {
  const m = require('./files-ops.js');
  assert.deepStrictEqual(m.validateRelativePath('a'), { ok: true, name: 'a' });
  assert.deepStrictEqual(m.validateRelativePath('a/b/c'), { ok: true, name: 'a/b/c' });
  assert.deepStrictEqual(m.validateRelativePath('/a/b'), { ok: true, name: 'a/b' });
  assert.strictEqual(m.validateRelativePath('../x').ok, false);
  assert.strictEqual(m.validateRelativePath('a//b').ok, false);
  assert.strictEqual(m.validateRelativePath('a/./b').ok, false);
  assert.strictEqual(m.validateRelativePath('').ok, false);
  assert.strictEqual(m.validateRelativePath('a/b:c').ok, false);
});

test('非 Latin-1 路径改发编码头（fetch 头只接受 ISO-8859-1）', () => {
  // 缺陷（2026-12-12 实测）：中文/日文/emoji 文件名放进 X-File-Path 会让 fetch 抛
  // TypeError（界面只显示浏览器内部错误），而中文正是本产品的主要文件名语言。
  const zh = m.uploadHeaders('sub/中文 文件.txt', 'abc', 1700000000000);
  assert.strictEqual(zh['X-File-Path'], undefined, '不得把非 Latin-1 放进明文头');
  assert.strictEqual(zh['X-File-Path-Enc'], encodeURIComponent('sub/中文 文件.txt'),
    '必须改发百分号编码头（服务端解码后保留子目录）');
  // 纯 ASCII 仍走历史明文头（服务端两个都认，但明文头可读、便于排障）。
  const ascii = m.uploadHeaders('jav/a.mp4', 'abc', 1700000000000);
  assert.strictEqual(ascii['X-File-Path'], 'jav/a.mp4');
  assert.strictEqual(ascii['X-File-Path-Enc'], undefined);
});

test('isHeaderSafe：控制字符/Latin-1 之外都判不安全', () => {
  assert.strictEqual(m.isHeaderSafe('a.txt'), true);
  assert.strictEqual(m.isHeaderSafe('café.txt'), true, 'Latin-1 范围（é=0xE9）是允许的');
  assert.strictEqual(m.isHeaderSafe('中文.txt'), false);
  assert.strictEqual(m.isHeaderSafe('emoji🎬.txt'), false);
  assert.strictEqual(m.isHeaderSafe('ab'), false, '控制字符不安全');
});

test('batchFailSummary：部分失败要给出「哪几项 + 原因」', () => {
  const one = m.batchFailSummary([
    { filename: 'a.txt', success: true },
    { filename: 'pre-a.txt', success: false, message: '目标已存在' },
  ]);
  assert.strictEqual(one.total, 2);
  assert.strictEqual(one.ok, 1);
  assert.deepStrictEqual(one.failed, ['pre-a.txt（目标已存在）']);
  assert.strictEqual(one.more, 0);

  const many = m.batchFailSummary([
    { filename: 'x', success: false, message: 'e1' },
    { filename: 'y', success: false, message: 'e2' },
    { filename: 'z', success: false, message: 'e3' },
    { filename: 'w', success: false, message: 'e4' },
  ], 2);
  assert.deepStrictEqual(many.failed, ['x（e1）', 'y（e2）']);
  assert.strictEqual(many.more, 2, '其余项折算成「另有 N 项」');

  // 缺字段时不崩：filename/message 都可空
  const empty = m.batchFailSummary([{ success: false }]);
  assert.deepStrictEqual(empty.failed, ['?（失败）']);
  assert.deepStrictEqual(m.batchFailSummary(null), { total: 0, ok: 0, failed: [], more: 0 });
});

test('batchFailSummary 兼容云端任务的 {task_id, ok, error} 字段（两处共用一份实现）', () => {
  const r = m.batchFailSummary([
    { task_id: 'cloud-1', ok: true },
    { task_id: 'cloud-2', ok: false, error: '状态不允许重试' },
  ]);
  assert.strictEqual(r.ok, 1);
  assert.deepStrictEqual(r.failed, ['cloud-2（状态不允许重试）']);
  // 两种字段名混用也能算（调用方不会混，但兼容层必须稳定）
  const mixed = m.batchFailSummary([
    { filename: 'a.txt', success: false, message: '目标已存在' },
    { task_id: 't1', ok: false, error: 'boom' },
  ]);
  assert.deepStrictEqual(mixed.failed, ['a.txt（目标已存在）', 't1（boom）']);
});
