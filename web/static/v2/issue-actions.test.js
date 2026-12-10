// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { actionsFor, diagnosticText, taskIDOf, isTerminal } = require('./issue-actions.js');

test('已解决/已忽略的事项不给任何动作（避免误操作）', () => {
  assert.deepStrictEqual(actionsFor({ status: 'resolved', kind: 'cloud_download_failed' }), []);
  assert.deepStrictEqual(actionsFor({ status: 'ignored', kind: 'other' }), []);
  assert.strictEqual(isTerminal('resolved'), true);
  assert.strictEqual(isTerminal('needs_human'), false);
});

test('retryable=false 不给「重试」（服务端判定重试也不会好）', () => {
  const ids = actionsFor({ status: 'needs_human', kind: 'blob_pending_verify', retryable: false }).map((a) => a.id);
  assert.ok(!ids.includes('retry'), `不应给重试，得到 ${ids}`);
  // 人工处置与复制诊断仍须在（闭环不能被砍）
  assert.ok(ids.includes('resolve'));
  assert.ok(ids.includes('copy-diagnostic'));
});

test('retryable 缺省按可重试（兼容旧接口）', () => {
  const ids = actionsFor({ status: 'open', kind: 'blob_pending_verify' }).map((a) => a.id);
  assert.ok(ids.includes('retry'));
});

test('云任务事项：有 task id 才给打包/预览（否则点了必然报错）', () => {
  const withID = actionsFor({
    status: 'needs_human', kind: 'cloud_download_failed',
    detail: 'task=abc123；source=https://example.com/x',
  }).map((a) => a.id);
  assert.ok(withID.includes('archive') && withID.includes('preview'), `得到 ${withID}`);

  const withoutID = actionsFor({ status: 'needs_human', kind: 'cloud_download_failed', detail: '无任务号' }).map((a) => a.id);
  assert.ok(!withoutID.includes('archive') && !withoutID.includes('preview'),
    `无 task id 不应给产物类动作，得到 ${withoutID}`);
});

test('非云任务事项不给打包/预览（与产物无关）', () => {
  const ids = actionsFor({ status: 'open', kind: 'blob_pending_verify', detail: 'task=xyz' }).map((a) => a.id);
  assert.ok(!ids.includes('archive') && !ids.includes('preview'));
});

test('每个动作都带 label 与 hint（按钮必须有可读文案与说明）', () => {
  for (const a of actionsFor({ status: 'open', kind: 'cloud_download_failed', detail: 'task=t1' })) {
    assert.ok(a.id && a.label && a.hint, `动作不完整：${JSON.stringify(a)}`);
  }
});

test('taskIDOf：从 detail 提取，分号/中文分号/空白都能断开', () => {
  assert.strictEqual(taskIDOf({ detail: 'task=abc' }), 'abc');
  assert.strictEqual(taskIDOf({ detail: 'x；task=def；y' }), 'def');
  assert.strictEqual(taskIDOf({ detail: 'task=ghi rest' }), 'ghi');
  assert.strictEqual(taskIDOf({ detail: 'task=xyz;more' }), 'xyz');
  assert.strictEqual(taskIDOf({ detail: '无' }), '');
  assert.strictEqual(taskIDOf({}), '');
  assert.strictEqual(taskIDOf(null), '');
});

test('diagnosticText：包含定位与诊断关键字段（供粘贴工单）', () => {
  const txt = diagnosticText({
    kind: 'cloud_download_failed', status: 'needs_human', id: 'I-1', volume: 'main',
    path: 'a/b.bin', detail: 'task=t1；source=u', attempts: 3, occurrences: 5,
    last_error: 'EOF', last_seen: '2026-11-28T00:00:00Z', source: 'upload',
  });
  // 明细里的 `task=` 不再原样重复整段说明，但任务 id 作为独立字段保留（工单/复查要用）。
  for (const want of ['cloud_download_failed', 'needs_human', 'I-1', 'main', 'a/b.bin', '任务: t1',
    '3 次', '5 次', 'EOF', '2026-11-28', 'upload']) {
    assert.ok(txt.includes(want), `诊断文本缺少 ${want}：\n${txt}`);
  }
});

test('diagnosticText：缺字段时不产出 undefined/NaN（粘贴出去要能读）', () => {
  const txt = diagnosticText({ kind: 'other', status: 'open' });
  assert.ok(!/undefined|NaN/.test(txt), `诊断文本有脏值：\n${txt}`);
  assert.ok(txt.includes('尝试: 0 次'));
});

test('diagnosticText：错误文本只出现一次（此前 detail 重复三遍，粘贴上千字）', () => {
  const detail = '校验失败：远端与本地不一致（第 1 段）' + 'y'.repeat(150);
  const txt = diagnosticText({ kind: 'blob_read_failed', status: 'needs_human', id: 'X', detail: detail, attempts: 1 });
  const hits = txt.split('校验失败').length - 1;
  assert.strictEqual(hits, 1, `错误文本应只出现一次，实际 ${hits} 次：
${txt}`);
  assert.ok(txt.length < 600, `诊断文本过长（${txt.length}）：
${txt}`);
});

test('diagnosticText：补上「存在多久 / 下次重试 / 会不会自动重试」', () => {
  const txt = diagnosticText({
    kind: 'blob_read_failed', status: 'retrying', id: 'X', attempts: 0,
    first_seen: '2026-12-01T00:00:00Z', next_retry_at: '2026-12-11T00:00:00Z',
  });
  assert.ok(txt.includes('首次发现: 2026-12-01'), txt);
  assert.ok(txt.includes('下次重试: 2026-12-11'), txt);

  const noRetry = diagnosticText({ kind: 'blob_read_failed', status: 'needs_human', id: 'Y', retryable: false });
  assert.ok(noRetry.includes('不会（需人工处理）'), noRetry);
});

test('diagnosticText：超长字段截断并标注（粘贴到限长输入框不被截半）', () => {
  const txt = diagnosticText({
    kind: 'blob_read_failed', status: 'needs_human', id: 'Z',
    path: 'p/' + 'a'.repeat(400), last_error: 'e'.repeat(900), attempts: 0,
  });
  assert.ok(txt.includes('已截断'), '长字段必须显式标注截断');
  assert.ok(txt.length <= 1600, `总体长度应 <= 1600，实际 ${txt.length}`);
});
