// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const u = require('./audit-upload.js');

test('effectiveVolume：显式 Volume 优先，旧记录回退 detail 的 volume=', () => {
  assert.strictEqual(u.effectiveVolume({ volume: 'baidu3', detail: 'volume=other sink=true' }), 'baidu3');
  assert.strictEqual(u.effectiveVolume({ detail: 'volume=baidu3 sink=true' }), 'baidu3');
  assert.strictEqual(u.effectiveVolume({ detail: 'chunked=true volume=v1' }), 'v1');
  assert.strictEqual(u.effectiveVolume({ detail: 'no volume here' }), '');
  assert.strictEqual(u.effectiveVolume(null), '');
});

test('uploadTrace：仅识别 meta.upload_trace 对象；缺失/非法返回 null', () => {
  const t = { version: 1, mode: 'simple', total_ms: 10, phases: [], md5: { status: 'converged' } };
  assert.deepStrictEqual(u.uploadTrace({ meta: { upload_trace: t } }), t);
  assert.strictEqual(u.uploadTrace({ meta: {} }), null);
  assert.strictEqual(u.uploadTrace({ meta: { upload_trace: 'x' } }), null);
  assert.strictEqual(u.uploadTrace({}), null);
  assert.strictEqual(u.uploadTrace(null), null);
});

test('md5Kind：首次即收敛/已收敛/待收敛/旧记录', () => {
  assert.strictEqual(u.md5Kind({ status: 'converged', first_pass_converged: true }), 'first');
  assert.strictEqual(u.md5Kind({ status: 'converged', first_pass_converged: false }), 'converged');
  assert.strictEqual(u.md5Kind({ status: 'pending', pending_blobs: 1 }), 'pending');
  assert.strictEqual(u.md5Kind({ status: 'converged', pending_blobs: 2 }), 'pending');
  assert.strictEqual(u.md5Kind(null), 'legacy');
});

test('topPhases：write 的子阶段不占顶层；按开始时间排序', () => {
  const trace = {
    total_ms: 1000,
    phases: [
      { name: 'verify', start_ms: 900, dur_ms: 50 },
      { name: 'remote_upload', start_ms: 200, dur_ms: 600 },
      { name: 'route', start_ms: 100, dur_ms: 100 },
      { name: 'write', start_ms: 100, dur_ms: 900 },
      { name: 'ingest', start_ms: 0, dur_ms: 100 },
    ],
  };
  assert.deepStrictEqual(u.topPhases(trace).map((p) => p.name), ['ingest', 'route', 'write']);
  // 未见 write 时不能吞掉子阶段（旧/不完整 trace 仍可见）
  const noWrite = { total_ms: 100, phases: [{ name: 'encrypt', start_ms: 0, dur_ms: 10 }] };
  assert.deepStrictEqual(u.topPhases(noWrite).map((p) => p.name), ['encrypt']);
});

test('waterfallRows：write 后紧跟子阶段，标注 child 且子阶段按开始时间排序', () => {
  const trace = {
    total_ms: 14098,
    phases: [
      { name: 'ingest', start_ms: 0, dur_ms: 201, bytes: 67108864 },
      { name: 'route', start_ms: 201, dur_ms: 1750 },
      { name: 'write', start_ms: 1952, dur_ms: 12145, bytes: 67108864 },
      { name: 'encrypt', start_ms: 2132, dur_ms: 703, bytes: 67108864 },
      { name: 'remote_upload', start_ms: 3984, dur_ms: 8623, bytes: 60747171 },
      { name: 'verify', start_ms: 12993, dur_ms: 689 },
    ],
  };
  const rows = u.waterfallRows(trace);
  assert.deepStrictEqual(rows.map((r) => r.name), ['ingest', 'route', 'write', 'encrypt', 'remote_upload', 'verify']);
  assert.deepStrictEqual(rows.map((r) => r.child), [false, false, false, true, true, true]);
  assert.strictEqual(rows[2].dur_ms, 12145);
});

test('miniSegments：按 total_ms 归一化；零时长与越界安全', () => {
  const trace = {
    total_ms: 10000,
    phases: [
      { name: 'ingest', start_ms: 0, dur_ms: 0 },
      { name: 'route', start_ms: 0, dur_ms: 2000 },
      { name: 'write', start_ms: 2000, dur_ms: 8000 },
    ],
  };
  const segs = u.miniSegments(trace);
  assert.strictEqual(segs.length, 2);
  assert.strictEqual(segs[0].name, 'route');
  assert.ok(Math.abs(segs[0].left - 0) < 1e-6);
  assert.ok(Math.abs(segs[0].width - 20) < 1e-6);
  assert.ok(Math.abs(segs[1].left - 20) < 1e-6);
  assert.ok(Math.abs(segs[1].width - 80) < 1e-6);
  assert.deepStrictEqual(u.miniSegments({ total_ms: 0, phases: [] }), []);
});

test('filterUploadEvents：搜索/卷/状态筛选，且旧记录按开关决定是否保留', () => {
  const events = [
    { object: 'big.bin', volume: 'baidu3', meta: { upload_trace: { md5: { status: 'pending', pending_blobs: 1 } } } },
    { object: 'small.txt', volume: 'baidu3', meta: { upload_trace: { md5: { status: 'converged', first_pass_converged: true } } } },
    { object: 'legacy.bin', detail: 'volume=old', meta: {} },
  ];
  assert.deepStrictEqual(u.filterUploadEvents(events, { kind: 'all', showLegacy: false }).map((e) => e.object), ['big.bin', 'small.txt']);
  assert.deepStrictEqual(u.filterUploadEvents(events, { kind: 'pending', showLegacy: false }).map((e) => e.object), ['big.bin']);
  assert.deepStrictEqual(u.filterUploadEvents(events, { kind: 'first', showLegacy: false }).map((e) => e.object), ['small.txt']);
  assert.deepStrictEqual(u.filterUploadEvents(events, { query: 'OLD', showLegacy: true }).map((e) => e.object), ['legacy.bin']);
  assert.deepStrictEqual(u.filterUploadEvents(events, { volume: 'baidu3', kind: 'converged', showLegacy: false }).map((e) => e.object), ['small.txt']);
});

test('summarizeUploads：与后端同口径去重/首次即收敛/旧记录单列/卷回退', () => {
  const tr = (first) => ({ meta: { upload_trace: { md5: { status: 'converged', total_files: 1, converged_files: 1, first_pass_converged: first, total_blobs: 2, converged_blobs: 2, pending_blobs: 0 } } } });
  const events = [
    Object.assign({ action: 'upload', owner: 'o', volume: 'v1', object: 'a.bin', result: 'success' }, tr(true)),
    Object.assign({ action: 'upload', owner: 'o', volume: 'v2', object: 'a.bin', result: 'success' }, tr(false)),
    { action: 'upload', owner: 'o', volume: '', object: 'legacy.bin', result: 'success', detail: 'volume=v1' },
  ];
  const s = u.summarizeUploads(events);
  assert.strictEqual(s.total_files, 2);
  assert.strictEqual(s.converged_files, 2);
  assert.strictEqual(s.first_pass_converged_files, 1);
  assert.strictEqual(s.untracked_files, 1);
  assert.strictEqual(s.total_blobs, 4);
});

test('blobCounts/md5SubText：0 分块（空文件/无数据块）不得显示 0/0 blob', () => {
  assert.deepStrictEqual(u.blobCounts({ total_blobs: 0 }), { total: 0, conv: 0, pending: 0, hasBlob: false });
  assert.deepStrictEqual(u.blobCounts({ total_blobs: 3, converged_blobs: 2, pending_blobs: 1 }), { total: 3, conv: 2, pending: 1, hasBlob: true });
  const zero = { meta: { upload_trace: { md5: { status: 'converged', total_blobs: 0, converged_blobs: 0, pending_blobs: 0 } } } };
  assert.strictEqual(u.md5SubText(zero), '无数据分块');
  const normal = { meta: { upload_trace: { md5: { total_blobs: 2, converged_blobs: 2, pending_blobs: 0 } } } };
  assert.strictEqual(u.md5SubText(normal), 'blob 2/2');
  const pending = { meta: { upload_trace: { md5: { total_blobs: 6, converged_blobs: 5, pending_blobs: 1 } } } };
  assert.strictEqual(u.md5SubText(pending), 'blob 5/6 · 待 1');
});

test('blobSegments：分段上限避免大 blob 数渲染膨胀；无 blob 返回空', () => {
  assert.deepStrictEqual(u.blobSegments(0, 0, 8), []);
  assert.deepStrictEqual(u.blobSegments(2, 2, 8), [true, true]);
  const capped = u.blobSegments(5, 6, 8);
  assert.equal(capped.length, 6);
  assert.equal(capped.filter(Boolean).length, 5);
  const big = u.blobSegments(90, 100, 10);
  assert.equal(big.length, 10);
  assert.equal(big.filter(Boolean).length, 9);
  assert.equal(u.blobSegments(5, 2, 8).filter(Boolean).length, 2);
});

test('格式化：时长/字节/速率不编造数值', () => {
  assert.strictEqual(u.fmtDur(0), '0ms');
  assert.strictEqual(u.fmtDur(31), '31ms');
  assert.strictEqual(u.fmtDur(14098), '14.10s');
  assert.strictEqual(u.fmtDur(314200), '5m 14.2s');
  assert.strictEqual(u.fmtDur(-1), '—');
  assert.strictEqual(u.fmtBytes(1024), '1.0 KiB');
  assert.strictEqual(u.fmtBytes(64 * 1024 * 1024), '64.0 MiB');
  assert.strictEqual(u.fmtBytes(0), '—');
  assert.strictEqual(u.fmtRate(96), '96 B/s');
  assert.strictEqual(u.fmtRate(4760169), '4.54 MiB/s');
  assert.strictEqual(u.fmtRate(0), '');
});
