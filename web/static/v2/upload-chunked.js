// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 分块上传（P1d）：与旧版 sclient 协议一致（init → status → chunk* → complete）。
// 纯函数（阈值/分块索引）可 Node 单测；网络部分经注入的 api/util/crypto 完成。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2chunked = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  var BASE = 4 * 1024 * 1024;
  var MAX = 64 * 1024 * 1024;
  var SIMPLE_LIMIT = 8 * 1024 * 1024;
  var MAX_CHUNK_ATTEMPTS = 3;
  var MAX_COMPLETE_REPAIRS = 2;

  function parseChunkResult(resp, txt) {
    var body = {};
    var parsed = false;
    try { body = txt ? JSON.parse(txt) : {}; parsed = true; } catch (e) { body = {}; }
    var status = (resp && resp.status) || 0;
    if (resp && resp.ok && body && body.success === true) { return { ok: true }; }
    var hasFlag = !!(body && Object.prototype.hasOwnProperty.call(body, 'should_retry'));
    var retryable = hasFlag ? (body.should_retry === true)
      : (status >= 500 || status === 408 || status === 429 || (!parsed && status < 400));
    var msg = (body && (body.message || body.error)) || ('HTTP ' + status);
    return { ok: false, retryable: retryable, message: msg };
  }

  function parseCompleteResult(resp, txt) {
    var body = {};
    try { body = txt ? JSON.parse(txt) : {}; } catch (e) { body = {}; }
    var status = (resp && resp.status) || 0;
    return { ok: !!(resp && resp.ok && body && body.success === true), status: status, body: body };
  }

  function normalizeMismatch(list, totalChunks) {
    if (!Array.isArray(list)) { return []; }
    var seen = {};
    var out = [];
    list.forEach(function (v) {
      var n = Number(v);
      if (!isFinite(n) || Math.floor(n) !== n || n < 0 || n >= totalChunks || seen[n]) { return; }
      seen[n] = true;
      out.push(n);
    });
    out.sort(function (a, b) { return a - b; });
    return out;
  }

  /** 与服务端协商前的初始分块大小（init 返回的 chunk_size 为准）。 */
  function calcChunkSize(size) {
    var c = BASE;
    while (c * 512 < size && c < MAX) { c *= 2; }
    return Math.min(c, MAX);
  }

  /** 缺失分块优先；否则全量索引。 */
  function buildChunkIndices(totalChunks, missing) {
    if (Array.isArray(missing)) { return missing.slice(); }
    var out = [];
    for (var i = 0; i < totalChunks; i += 1) { out.push(i); }
    return out;
  }

  /** 上传会话 id：filename|size|mtimeNano|checksum 的 sha256 前 32 hex（对齐旧版）。 */
  function uploadIdFor(filename, totalSize, mtimeNano, checksum, sha256Hex) {
    return sha256Hex(filename + '|' + totalSize + '|' + mtimeNano + '|' + checksum)
      .then(function (hex) { return String(hex).substring(0, 32); });
  }

  /** 浏览器未完成上传记录（Node 单测无 window 时静默跳过）。 */
  function pendingStore() {
    return (typeof window !== 'undefined' && window.v2pending) ? window.v2pending : null;
  }

  /** 取消/暂停共用的哨兵错误（与 files-actions 的 E_CANCELLED 约定一致）。 */
  function cancelledError() {
    var err = new Error('上传已暂停');
    err.code = 'E_CANCELLED';
    return err;
  }

  /** 大文件增量 sha256（8MiB 以下一次读；以上按 64MiB 切片，避免整文件驻留内存）。 */
  function fileSha256(file, shaCtor, sha256Hex, onProgress, isCancelled) {
    if (file.size <= SIMPLE_LIMIT) {
      if (isCancelled && isCancelled()) { return Promise.reject(cancelledError()); }
      return file.arrayBuffer().then(function (buf) {
        if (isCancelled && isCancelled()) { throw cancelledError(); }
        var bytes = new Uint8Array(buf);
        if (onProgress) { onProgress(file.size, file.size); }
        return sha256Hex(bytes);
      });
    }
    var sha = new shaCtor();
    var cs = 64 * 1024 * 1024;
    var total = file.size;
    var acc = 0;
    var index = 0;
    var count = Math.ceil(total / cs);
    var step = function () {
      // 暂停/取消在哈希阶段也要能生效（此前要等整文件算完，大文件可等数分钟）。
      if (isCancelled && isCancelled()) { return Promise.reject(cancelledError()); }
      if (index >= count) { return Promise.resolve(sha.digest()); }
      var start = index * cs;
      var end = Math.min(start + cs, total);
      index += 1;
      return file.slice(start, end).arrayBuffer().then(function (buf) {
        sha.update(new Uint8Array(buf));
        acc += end - start;
        if (onProgress) { onProgress(acc, total); }
        return step();
      });
    };
    return step();
  }

  /**
   * 执行分块上传。
   * @param {Blob} file
   * @param {object} deps {api, util, cryptoLib, shaCtor, join}
   * @param {object} opts {subdir, onProgress(loaded,total), onSession(id), isCancelled()}
   */
  function uploadChunked(file, deps, opts) {
    var o = opts || {};
    var rel = deps.join(o.subdir || '', file.name);
    var mtimeNano = (file.lastModified || Date.now()) * 1e6;
    var chunkHint = calcChunkSize(file.size);
    var total = file.size;
    var checksum = '';
    var sessionId = '';
    var signal = o.signal;
    var serverChunk = chunkHint;
    var totalChunks = 0;
    var loaded = 0;

    function retryDelay(attempt) {
      var base = (o.retryDelayMs == null) ? 250 : Number(o.retryDelayMs);
      if (!isFinite(base) || base <= 0) { return Promise.resolve(); }
      var ms = Math.min(2000, base * Math.pow(2, Math.max(0, attempt - 1)));
      return new Promise(function (resolve) { setTimeout(resolve, ms); });
    }

    function updateUploaded(bytes) {
      loaded += bytes;
      var pending = pendingStore();
      if (pending) { pending.updateProgress(loaded, total); }
      if (o.onProgress) { o.onProgress(loaded, total); }
    }

    function uploadOneChunk(idx, countProgress) {
      var start = idx * serverChunk;
      var end = Math.min(start + serverChunk, total);
      var attempt = 0;
      function once() {
        if (o.isCancelled && o.isCancelled()) { return Promise.reject(cancelledError()); }
        return file.slice(start, end).arrayBuffer().then(function (buf) {
          var bytes = new Uint8Array(buf);
          return deps.cryptoLib.sha256Hex(bytes).then(function (chunkSum) {
            var mp = deps.util.buildMultipart(
              { upload_id: sessionId, chunk_index: String(idx), chunk_checksum: chunkSum },
              { name: 'chunk', filename: String(idx).padStart(5, '0') + '.chunk', contentType: 'application/octet-stream', bytes: bytes }
            );
            return deps.api.request('POST', '/upload/chunk', { body: mp.body, contentType: mp.contentType, signal: signal })
              .then(function (resp) {
                return resp.text().then(
                  function (txt) { return parseChunkResult(resp, txt); },
                  function (err) {
                    return { ok: false, retryable: !(err && err.name === 'AbortError'), message: (err && err.message) || '上传失败', error: err };
                  }
                );
              }, function (err) {
                return { ok: false, retryable: !(err && err.name === 'AbortError'), message: (err && err.message) || '上传失败', error: err };
              });
          });
        }).then(function (res) {
          if (res.ok) {
            if (countProgress) { updateUploaded(end - start); }
            return;
          }
          if (o.isCancelled && o.isCancelled()) { throw cancelledError(); }
          if (res.error && res.error.name === 'AbortError') { throw res.error; }
          if (res.retryable && attempt + 1 < MAX_CHUNK_ATTEMPTS) {
            attempt += 1;
            if (o.onChunkRetry) { o.onChunkRetry({ index: idx, attempt: attempt, message: res.message }); }
            return retryDelay(attempt).then(once);
          }
          var err = new Error(res.message || ('分块 ' + idx + ' 上传失败'));
          err.chunkIndex = idx;
          err.retryable = false;
          throw err;
        });
      }
      return once();
    }

    function uploadChunkIndices(indices, countProgress) {
      var seq = Promise.resolve();
      indices.forEach(function (idx) {
        seq = seq.then(function () { return uploadOneChunk(idx, countProgress); });
      });
      return seq;
    }

    function requestComplete() {
      if (o.isCancelled && o.isCancelled()) { return Promise.reject(cancelledError()); }
      var body = new TextEncoder().encode(JSON.stringify({ upload_id: sessionId }));
      return deps.api.request('POST', '/upload/complete', { body: body, contentType: 'application/json', signal: signal })
        .then(function (resp) {
          return resp.text().then(function (txt) { return parseCompleteResult(resp, txt); });
        });
    }

    function completeWithRetry() {
      var repairs = 0;
      function once() {
        if (o.isCancelled && o.isCancelled()) { return Promise.reject(cancelledError()); }
        if (o.onCompleteStart) { o.onCompleteStart(sessionId, repairs); }
        return requestComplete().then(function (res) {
          if (res.ok) {
            if (o.onCompleteStop) { o.onCompleteStop('done'); }
            return res.body;
          }
          var mismatch = normalizeMismatch(res.body && res.body.mismatch_chunks, totalChunks);
          if (mismatch.length > 0 && repairs < MAX_COMPLETE_REPAIRS) {
            repairs += 1;
            if (o.onCompleteStop) { o.onCompleteStop('repair'); }
            if (o.onCompleteRetry) { o.onCompleteRetry({ indices: mismatch.slice(), round: repairs }); }
            return uploadChunkIndices(mismatch, false).then(once);
          }
          if (o.onCompleteStop) { o.onCompleteStop('error'); }
          var err = new Error((res.body && res.body.message) || ('HTTP ' + res.status));
          err.mismatchChunks = mismatch;
          throw err;
        }, function (err) {
          if (o.onCompleteStop) { o.onCompleteStop('error'); }
          throw err;
        });
      }
      return once();
    }

    return fileSha256(file, deps.shaCtor, deps.cryptoLib.sha256Hex, o.onHashProgress, o.isCancelled)
      .then(function (sum) {
        checksum = sum;
        return uploadIdFor(rel, total, mtimeNano, checksum, deps.cryptoLib.sha256Hex);
      })
      .then(function (uploadId) {
        return deps.api.json('POST', '/upload/init', {
          body: new TextEncoder().encode(JSON.stringify({
            upload_id: uploadId,
            filename: rel,
            volume: o.volume || undefined,
            total_size: total,
            chunk_size: chunkHint,
            total_chunks: Math.ceil(total / chunkHint),
            file_checksum: checksum,
            file_mod_time: mtimeNano
          })),
          contentType: 'application/json',
          signal: signal
        }).then(function (init) {
          if (!init.success) { throw new Error(init.message || '初始化失败'); }
          if (init.upload_id === 'already_exists') { return { skipped: true, outcome: 'unchanged' }; }
          sessionId = init.upload_id;
          if (o.onSession) { o.onSession(sessionId); }
          var pending = pendingStore();
          if (pending) {
            pending.save({
              name: rel, base: file.name, size: total, mtime: file.lastModified || 0,
              dir: o.subdir || '',
              uploadID: sessionId, total: total, received: 0, ts: Date.now()
            });
          }
          return deps.api.json('GET', '/upload/status?upload_id=' + encodeURIComponent(sessionId), { signal: signal })
            .catch(function (e) {
              // 取消/暂停触发的 abort 必须上抛（不能伪装成「无会话」继续跑）。
              if (e && e.name === 'AbortError') { throw e; }
              return {};
            })
            .then(function (st) {
              serverChunk = init.chunk_size || chunkHint;
              totalChunks = Math.ceil(total / serverChunk);
              var indices = buildChunkIndices(totalChunks, st && st.success ? st.missing_chunks : null);
              // 断点续传：已接收分块按字节计入初始进度（避免从 0% 跳变）。
              var missingBytes = 0;
              (st && st.success && Array.isArray(st.missing_chunks) ? st.missing_chunks : []).forEach(function (idx) {
                var start = idx * serverChunk;
                missingBytes += Math.min(start + serverChunk, total) - start;
              });
              loaded = st && st.success ? Math.max(0, total - missingBytes) : 0;
              if (loaded > 0) {
                var pending = pendingStore();
                if (pending) { pending.updateProgress(loaded, total); }
                if (o.onProgress) { o.onProgress(loaded, total); }
              }
              return uploadChunkIndices(indices, true).then(function () {
                if (o.isCancelled && o.isCancelled()) { throw cancelledError(); }
                var pending = pendingStore();
                if (pending) { pending.clear(); }
                return completeWithRetry().then(function (done) {
                  // outcome 由服务端给出（created/replaced/unchanged）；旧服务端无此字段 ⇒ 留空，
                  // 视图按「未标注」处理（绝不猜 created）。
                  return { skipped: false, uploadId: sessionId, checksum: done.file_checksum || checksum, outcome: done.outcome || '' };
                });
              });
            });
        });
      });
  }

  return {
    SIMPLE_LIMIT: SIMPLE_LIMIT,
    calcChunkSize: calcChunkSize,
    buildChunkIndices: buildChunkIndices,
    uploadIdFor: uploadIdFor,
    uploadChunked: uploadChunked
  };
});
