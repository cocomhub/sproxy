// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

/**
 * vol-hints.js —— 用户卷「不可用」原因的**统一解读**（老 UI 与 v2 控制台共用）。
 *
 * 为什么抽成共享模块（2026-12-05）：服务端 `state`/`reason`（`GET /api/volumes/user`）是内部术语
 * （如 `enclosure: 同一源路径被多个封装卷声明: baidu 与 vault 同时声明 "mydisk:s"`），两个 UI
 * 都需要把它翻成「怎么做」。若各写一份，措辞会漂移 —— 本仓已有多次「同语义两实现」的教训。
 *
 * 约定：**未匹配的原因返回空串**（不编造建议）；调用方用原文做 `title` 兜底。
 */
(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
    return;
  }
  root.volHints = factory();
})(typeof self !== 'undefined' ? self : this, function () {
  /** disabledVolumeTip 把服务端原因映射成可操作建议（未知原因 ⇒ 空串）。 */
  function disabledVolumeTip(reason) {
    var r = String(reason == null ? '' : reason);
    if (!r) { return ''; }
    if (r.indexOf('同一源路径被多个封装卷声明') >= 0) {
      return '与另一个卷争用同一源目录：修改本卷的 target，或删除本卷';
    }
    if (r.indexOf('后端构造失败') >= 0) {
      return '后端配置/凭据可能失效：检查该卷的 extra 配置后重建';
    }
    if (r.indexOf('注册失败') >= 0) {
      return '与现有卷重名或已存在：改卷名或先移除同名卷';
    }
    if (r.indexOf('type=enclosure') >= 0) {
      return '该类型不可持久化：改写为 wrapper 类型 + extra.source';
    }
    return '';
  }

  return { disabledVolumeTip: disabledVolumeTip };
});
