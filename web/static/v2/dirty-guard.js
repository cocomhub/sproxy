// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// dirty-guard.js —— **「异步回填不得冲掉用户正在编辑的内容」的唯一实现**（L0 纯函数工具）。
//
// 为什么需要（2026-12-04 两次实测）：同一判据曾在三处各写一份
// （`files-inspector` 的 meta 编辑框、`config-console` 的表单、`settings` 的默认删除方式），
// 每次都是「GET 回来就无条件写进表单」⇒ 用户的未保存输入被静默覆盖：
//
//   - meta 编辑框：迟到响应把默认 `{}` 写进半输入态 ⇒ 保存时报
//     `JSON 非法：Unexpected non-whitespace character after JSON at position 2`（CI 实测）；
//   - 配置分区：切走再切回触发 re-init ⇒ 改了一半的「日志文件/存储上限」被服务端旧值覆盖。
//
// 判据（三条，任一不满足即**不得**回填）：
//   ① 用户没动过（dirty=false）；
//   ② 本次打开还没预填过（prefilled=false）——挡住迟到/重复响应；
//   ③ 目标当前为空（value 为空）——框里已有内容就可能有人在写。
// 显式 `force`（用户点「重新载入」/保存成功后的刷新）跳过全部判据。
//
// 「框是空的」≠「没人正在动它」：只判 `!value` 恰好在「用户清空后正在重输」时成立。

'use strict';

(function (root) {
  'use strict';

  /**
   * allowPrefill 判断「能否把服务端值写进表单控件」。
   *
   * @param {boolean} isDirty 用户是否已改动（由调用方用 input/change 事件维护）
   * @param {{value?: string, prefilled?: boolean, force?: boolean}} [opts]
   *   - `value`：控件当前值（非空 ⇒ 拒绝）
   *   - `prefilled`：本次打开是否已预填过（真 ⇒ 拒绝）
   *   - `force`：显式覆盖（真 ⇒ 直接允许）
   * @returns {boolean}
   */
  function allowPrefill(isDirty, opts) {
    var o = opts || {};
    if (o.force) { return true; }
    if (isDirty) { return false; }
    if (o.prefilled) { return false; }
    return !o.value;
  }

  /**
   * track 创建一个编辑态跟踪器（dirty 标记 + 复位），供视图挂到自己的表单上。
   *
   * 用法：`var g = v2dirty.track();` → 控件 `input`/`change` 时 `g.mark()`；
   * 保存成功或「重新载入」时 `g.reset()`；回填前 `v2dirty.allowPrefill(g.dirty(), {...})`。
   */
  function track() {
    var dirty = false;
    return {
      mark: function () { dirty = true; },
      reset: function () { dirty = false; },
      dirty: function () { return dirty; }
    };
  }

  var api = { allowPrefill: allowPrefill, track: track };

  if (typeof module !== 'undefined' && module.exports) { module.exports = api; }
  if (root) { root.v2dirty = api; }
})(typeof window !== 'undefined' ? window : null);
