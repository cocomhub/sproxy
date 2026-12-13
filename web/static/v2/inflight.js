// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 写操作的**在途保护**（唯一实现，`v2inflight`）。
//
// 动机（2026-11-30 体验审计）：本仓写操作按钮大量散落在各处，绝大多数**没有**提交期间禁用。
// 后果在 CI/真机上都能复现：
//   - 连点「删除」⇒ 同一文件多次删除（第二次 404，toast 报错，看起来像"删除失败"）；
//   - 连点「标记解决」/「撤销分享」⇒ 重复请求；
//   - 慢网络下用户看不到任何"进行中"信号，**越没反馈越容易连点**（正反馈恶化）。
//
// 已有先例：`v2confirm` 在异步提交期间禁用按钮（#1405）—— 那是**对话框**内的做法。
// 本模块把这套语义抽出来，供**任意按钮/入口**复用：
//
//	btn.onclick = v2inflight.guard(btn, function () { return api.json('POST', ...); });
//
// 语义：
//   1. 执行期间 `disabled = true`（并记录原 aria-busy），重复触发**直接忽略**；
//   2. 返回的 Promise 结束（成功/失败）后恢复可用；
//   3. 可选 `opts.label`：执行期间把按钮文案换成「处理中…」，结束后还原；
//   4. 失败时**不吞异常**（原样 reject），由调用方的 catch 决定如何提示。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2inflight = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /**
   * 给一个按钮包上「在途保护」。
   *
   * @param {HTMLElement} btn 触发按钮（可为 null ⇒ 退化为不保护，直接调用）
   * @param {function(): (Promise|any)} fn 实际动作（返回 Promise 时才会真正禁用）
   * @param {{label?: string}} [opts] label：执行期间替换的文案
   * @returns {function(): (Promise|any)}
   */
  function guard(btn, fn, opts) {
    var o = opts || {};
    var busy = false;
    return function () {
      if (busy) { return undefined; }   // 重复触发：忽略（不重复提交）
      var out;
      try {
        out = fn.apply(this, arguments);
      } catch (e) {
        throw e;                        // 同步异常不改变 busy（也没进入 busy）
      }
      if (!out || typeof out.then !== 'function') { return out; }  // 非异步动作：不保护
      busy = true;
      var restore = enter(btn, o.label);
      // `afterRestore`：恢复按钮态**之后**再跑一次调用方的同步逻辑。
      //
      // 为什么需要（2026-12-13 实测）：编辑面的保存按钮按「有改动才启用」，
      // 保存成功后 `sync()` 把它禁用 —— 但 `restore()` 会用**点击时记录的** `prevDisabled=false`
      // 无条件写回 ⇒ 按钮又变可点，用户看到「刚保存完却还能再点一次」。
      // 顺序必须是 restore → 再 sync（反过来会被 restore 覆盖）。
      var afterRestore = function () {
        if (typeof o.afterRestore === 'function') { o.afterRestore(); }
      };
      return out.then(function (v) {
        busy = false;
        restore();
        afterRestore();
        return v;
      }, function (e) {
        busy = false;
        restore();
        afterRestore();
        throw e;                        // 失败**不吞**，交给调用方提示
      });
    };
  }

  /** 进入 busy 态，返回恢复函数（幂等）。 */
  function enter(btn, label) {
    if (!btn) { return function () {}; }
    var prevText = null;
    var prevDisabled = !!btn.disabled;
    btn.disabled = true;
    if (btn.setAttribute) { btn.setAttribute('aria-busy', 'true'); }
    if (label) {
      prevText = btn.textContent;
      btn.textContent = label;
    }
    return function () {
      if (prevText !== null) { btn.textContent = prevText; }
      btn.disabled = prevDisabled;
      if (btn.removeAttribute) { btn.removeAttribute('aria-busy'); }
    };
  }

  return { guard: guard, enter: enter };
});
