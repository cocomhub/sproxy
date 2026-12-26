// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
// 后台任务（卷索引重建 / 用户卷创建）的**异步状态轮询**（唯一实现，`v2refresh`）。
//
// 为什么需要（2026-12-05 首次接入，2026-12-07 抽成唯一实现）：
// 大卷全量重扫实测 > 5 分钟（1451 容器），同步 `POST /api/volumes/refresh` 会被客户端超时
// 误判为失败（服务端仍在跑）。服务端早已支持 `?async=true` + `GET /api/volumes/refresh/status`
// —— CLI 与文件页在用，控制台的「刷新卷」还在发同步请求：用户点一下**几分钟没有任何反馈**，
// 很自然地再点一次（又一轮全量重扫）。
//
// 用户卷后台创建同理（`POST /api/volumes/user?async=true` +
// `GET /api/volumes/user/status?name=<n>`）：扫描期间卷不进入数据面，前端显示「扫描中」并轮询。
//
// 语义：
//   - `poll(vol, doneMsg)`：轮询刷新状态直到 `running=false`，按 `st.error` 给成功/失败 toast；
//   - `pollVolumeCreate(name, doneMsg)`：轮询用户卷创建状态，返回最终状态对象（供调用方刷新列表）；
//   - 上限 600 次 × 3s ≈ 30 分钟（服务端任务上限 2h 的粗粒度兜底），超时**只提示不重试**。
//   - 调用方负责先发 `?async=true` 请求（本模块不猜服务端能力）。
'use strict';
(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2refresh = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** POLL_INTERVAL_MS 轮询间隔（服务端进度粒度足够，3s 足够细且不打满服务端）。 */
  var POLL_INTERVAL_MS = 3000;
  /** MAX_POLLS 轮询上限（600 × 3s ≈ 30 分钟）。 */
  var MAX_POLLS = 600;

  /**
   * pollStatus 通用轮询：GET url 直到 `running=false`；按 `st.error` 给 toast 并返回最终状态。
   *
   * @param {string} url 状态端点相对路径（含 query）
   * @param {string} doneMsg 完成时的兜底文案（服务端未给 message 时用）
   * @param {string} failPrefix 失败 toast 的前缀（如「刷新失败：」/「创建卷失败：」）
   * @returns {Promise<object|null>}
   */
  function pollStatus(url, doneMsg, failPrefix) {
    var api = (typeof window !== 'undefined') ? window.v2api : null;
    if (!api) { return Promise.resolve(null); }
    var tries = 0;
    var tick = function () {
      return api.json('GET', url)
        .then(function (st) {
          if (st && st.running) {
            tries += 1;
            if (tries > MAX_POLLS) { throw new Error('任务状态轮询超时（可稍后刷新页面查看结果）'); }
            return new Promise(function (r) { setTimeout(r, POLL_INTERVAL_MS); }).then(tick);
          }
          if (typeof window !== 'undefined' && window.v2toast) {
            var failed = !!(st && st.error);
            window.v2toast(failed ? 'bad' : 'ok',
              failed ? (failPrefix + st.error) : ((st && st.message) || doneMsg || '操作已完成'));
          }
          return st;
        });
    };
    return tick();
  }

  /**
   * poll 轮询某个卷的刷新状态直到完成。
   *
   * @param {string} vol 卷名（必填：服务端状态端点按卷查询）
   * @param {string} [doneMsg] 完成时的兜底文案（服务端未给 message 时用）
   * @returns {Promise<void>}
   */
  function poll(vol, doneMsg) {
    return pollStatus('/api/volumes/refresh/status?volume=' + encodeURIComponent(vol),
      doneMsg, '刷新失败：').then(function () {});
  }

  /**
   * pollVolumeCreate 轮询用户卷后台创建状态直到完成。
   *
   * @param {string} name 卷名（必填：按 owner+name 查询）
   * @param {string} [doneMsg] 完成时的兜底文案
   * @returns {Promise<object|null>} 最终状态（含 `error` 时可据此判定失败）
   */
  function pollVolumeCreate(name, doneMsg) {
    return pollStatus('/api/volumes/user/status?name=' + encodeURIComponent(name),
      doneMsg, '创建卷失败：');
  }

  return {
    poll: poll,
    pollVolumeCreate: pollVolumeCreate,
    POLL_INTERVAL_MS: POLL_INTERVAL_MS,
    MAX_POLLS: MAX_POLLS
  };
});
