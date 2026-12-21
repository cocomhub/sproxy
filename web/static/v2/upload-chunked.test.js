// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./upload-chunked.js');

test('calcChunkSize：4MiB 起、按 512 倍增长、封顶 64MiB', () => {
  assert.strictEqual(m.calcChunkSize(1 * 1024 * 1024), 4 * 1024 * 1024);
  assert.strictEqual(m.calcChunkSize(8 * 1024 * 1024), 4 * 1024 * 1024);
  assert.strictEqual(m.calcChunkSize(1024 ** 3), 4 * 1024 * 1024); // 4MiB*512 = 2GiB > 1GiB
  assert.strictEqual(m.calcChunkSize(3 * 1024 ** 4), 64 * 1024 * 1024);
});

test('buildChunkIndices：缺失列表优先、否则全量', () => {
  assert.deepStrictEqual(m.buildChunkIndices(3, [1]), [1]);
  assert.deepStrictEqual(m.buildChunkIndices(3, null), [0, 1, 2]);
  assert.deepStrictEqual(m.buildChunkIndices(0, null), []);
});

test('uploadIdFor：确定性 + 前 32 hex', async () => {
  const fake = (s) => Promise.resolve('abcdef0123456789abcdef0123456789ffff');
  assert.strictEqual(await m.uploadIdFor('a.mp4', 10, 1700000000000, 'chk', fake), 'abcdef0123456789abcdef0123456789');
  let seen = '';
  await m.uploadIdFor('a.mp4', 10, 1700000000000, 'chk', (s) => { seen = s; return Promise.resolve('x'); });
  assert.strictEqual(seen, 'a.mp4|10|1700000000000|chk');
});

test('SIMPLE_LIMIT：8MiB 边界', () => {
  assert.strictEqual(m.SIMPLE_LIMIT, 8 * 1024 * 1024);
});

test('哈希阶段响应暂停/取消：不等待整文件算完（E_CANCELLED）', async () => {
  let slices = 0;
  let checks = 0;
  const big = {
    name: 'big.bin', size: 128 * 1024 * 1024 + 1, lastModified: 1,
    slice() {
      slices += 1;
      return { arrayBuffer: () => Promise.resolve(new ArrayBuffer(1)) };
    }
  };
  const fakeSha = function () { return { update() {}, digest() { return Promise.resolve('x'); } }; };
  const deps = {
    join: (a, b) => (a ? a + '/' + b : b),
    shaCtor: fakeSha,
    cryptoLib: { sha256Hex: () => Promise.resolve('sum') },
    util: {}, api: {}
  };
  await assert.rejects(
    m.uploadChunked(big, deps, {
      subdir: '',
      isCancelled: () => { checks += 1; return checks > 1; }
    }),
    (e) => e && e.code === 'E_CANCELLED'
  );
  assert.strictEqual(slices, 1, '检测到暂停后不得继续读取后续 64MiB 分片');
});

/** fakeUploadEnv 构造最小 uploadChunked 夹具（小文件 10B、服务端 chunk=4B → 3 块）。 */
function fakeUploadEnv(opts) {
  const o = opts || {};
  const calls = { chunk: {}, complete: 0, status: 0, init: 0 };
  let completeN = 0;
  const file = {
    name: 'a.bin', size: 10, lastModified: 1,
    arrayBuffer: () => Promise.resolve(new ArrayBuffer(10)),
    slice(start, end) {
      return { arrayBuffer: () => Promise.resolve(new ArrayBuffer(end - start)) };
    }
  };
  const deps = {
    join: (a, b) => (a ? a + '/' + b : b),
    shaCtor: function () { return { update() {}, digest() { return Promise.resolve('x'); } }; },
    cryptoLib: { sha256Hex: () => Promise.resolve('chunk-sum') },
    util: {
      buildMultipart: (fields) => ({
        body: { idx: Number(fields.chunk_index) },
        contentType: 'multipart'
      })
    },
    api: {
      json: (method, path) => {
        if (path === '/upload/init') { calls.init += 1; return Promise.resolve({ success: true, upload_id: 'sess-1', chunk_size: 4 }); }
        if (path.indexOf('/upload/status') === 0) { calls.status += 1; return Promise.resolve({ success: false }); }
        throw new Error('unexpected json ' + method + ' ' + path);
      },
      request: (method, path, reqOpts) => {
        if (path === '/upload/chunk') {
          const idx = Number(reqOpts && reqOpts.body && reqOpts.body.idx);
          calls.chunk[idx] = (calls.chunk[idx] || 0) + 1;
          return Promise.resolve(o.chunkResponse(idx, calls.chunk[idx]));
        }
        if (path === '/upload/complete') {
          calls.complete += 1;
          completeN += 1;
          return Promise.resolve(o.completeResponse(completeN));
        }
        return Promise.reject(new Error('unexpected request ' + method + ' ' + path));
      }
    }
  };
  return { file, deps, calls };
}

// helper: 返回标准 Response-like 对象
function jsonResp(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status: status,
    text: () => Promise.resolve(typeof body === 'string' ? body : JSON.stringify(body))
  };
}

test('分块 should_retry 会重试同一分块（不静默算成功），成功后继续 complete', async () => {
  const env = fakeUploadEnv({
    chunkResponse: (idx, n) => {
      if (idx === 0 && n === 1) { return jsonResp(200, { success: false, should_retry: true, message: '校验不匹配' }); }
      return jsonResp(200, { success: true, chunk_index: idx });
    },
    completeResponse: () => jsonResp(200, { success: true, outcome: 'created' })
  });
  const retries = [];
  const res = await m.uploadChunked(env.file, env.deps, {
    subdir: '', retryDelayMs: 0,
    onChunkRetry: (info) => retries.push(info)
  });
  assert.strictEqual(res.outcome, 'created');
  assert.strictEqual(env.calls.chunk[0], 2, '第一条分块应先失败重试一次（不能静默算成功）');
  assert.strictEqual(retries.length, 1);
  assert.strictEqual(retries[0].index, 0);
  assert.strictEqual(retries[0].attempt, 1);
});

test('分块 409 should_retry（合并窗口）按 JSON should_retry 重试而非直接失败', async () => {
  const env = fakeUploadEnv({
    chunkResponse: (idx, n) => {
      if (idx === 0 && n === 1) { return jsonResp(409, { success: false, should_retry: true, message: '上传正在合并中' }); }
      return jsonResp(200, { success: true, chunk_index: idx });
    },
    completeResponse: () => jsonResp(200, { success: true, outcome: 'created' })
  });
  const res = await m.uploadChunked(env.file, env.deps, { subdir: '', retryDelayMs: 0 });
  assert.strictEqual(res.outcome, 'created');
  assert.strictEqual(env.calls.chunk[0], 2);
});

test('分块不可重试错误（413）立即失败，不浪费重试', async () => {
  const env = fakeUploadEnv({
    chunkResponse: () => jsonResp(413, { success: false, message: '单块超过限制' }),
    completeResponse: () => jsonResp(200, { success: true })
  });
  await assert.rejects(m.uploadChunked(env.file, env.deps, { subdir: '', retryDelayMs: 0 }), /单块超过限制/);
  assert.strictEqual(env.calls.chunk[0], 1);
});

test('complete 返回 mismatch_chunks 时只重传坏分片并再次 complete（成功收口）', async () => {
  const env = fakeUploadEnv({
    chunkResponse: (idx) => jsonResp(200, { success: true, chunk_index: idx }),
    completeResponse: (n) => {
      if (n === 1) { return jsonResp(400, { success: false, mismatch_chunks: [1], message: '文件校验失败' }); }
      return jsonResp(200, { success: true, outcome: 'replaced' });
    }
  });
  const retries = [];
  const starts = [];
  const res = await m.uploadChunked(env.file, env.deps, {
    subdir: '', retryDelayMs: 0,
    onCompleteStart: (id, round) => starts.push([id, round]),
    onCompleteRetry: (info) => retries.push(info)
  });
  assert.strictEqual(res.outcome, 'replaced');
  assert.strictEqual(env.calls.complete, 2);
  assert.strictEqual(retries.length, 1);
  assert.deepStrictEqual(retries[0].indices, [1]);
  // 初始 3 块各 1 次 + 修复时只重传 1 块 = 4 次 chunk 请求（0/2 不重传）。
  assert.strictEqual(env.calls.chunk[0], 1);
  assert.strictEqual(env.calls.chunk[1], 2);
  assert.strictEqual(env.calls.chunk[2], 1);
  assert.deepStrictEqual(starts.map((x) => x[1]), [0, 1]);
});

