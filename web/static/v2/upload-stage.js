// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 上传服务端阶段进度映射（GET /upload/status 的 stage / encrypt_* / remote_*）。
//
// 服务端写入阶段（加密 / 远端卷上传）由卷层经同步进度回调上报，`/upload/status`
// 按 upload_id 或 filename 暴露（协议字段全部 omitempty）。本模块只做**纯映射与归一**：
// 未知/缺失/非法值一律返回 null（调用方保持现有显示，不编造阶段与百分比）。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2uploadStage = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  var KNOWN = { encrypt: true, remote: true };

  function nonNeg(v) {
    var n = Number(v);
    if (!isFinite(n) || n < 0) { return 0; }
    return Math.floor(n);
  }

  /**
   * mapStage 把 /upload/status 响应映射为统一阶段快照。
   * @param {object} resp
   * @returns {{stage:string,done:number,total:number,pct:(number|null)}|null}
   */
  function mapStage(resp) {
    if (!resp || typeof resp !== 'object') { return null; }
    var stage = String(resp.stage || '');
    if (!KNOWN[stage]) { return null; }
    var done = stage === 'encrypt' ? nonNeg(resp.encrypt_done) : nonNeg(resp.remote_done);
    var total = stage === 'encrypt' ? nonNeg(resp.encrypt_total) : nonNeg(resp.remote_total);
    var pct = null;
    if (total > 0) {
      pct = Math.round(done / total * 100);
      if (pct < 0) { pct = 0; }
      if (pct > 100) { pct = 100; }
    }
    return { stage: stage, done: done, total: total, pct: pct };
  }

  return { mapStage: mapStage };
});
