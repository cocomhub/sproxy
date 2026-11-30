// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 轮询闸门（纯函数，唯一实现）。
//
// 为什么需要（2026-11-29 体验/能耗审计实测）：v2 传输页有两条固定轮询 ——
// 自动刷新 5s、链式下载 tick 3s —— 此前只用 `location.hash` 判断"在不在传输页"，
// **不看页面可见性**。于是切到别的标签页/最小化后仍每 3–5 秒打一次 `/api/cloud/tasks`
// （后台标签页的定时器不会被浏览器完全冻结，尤其是被 worker/音频保活的页面），
// 白白消耗服务端 QPS 与笔记本电量，且这些请求对用户毫无价值。
//
// 判据（三条都要满足才值得轮询）：
//   1. 当前路由匹配（在需要数据的页面上）；
//   2. 页面**可见**（`document.hidden === false`）；
//   3. 没有显式的关闭开关（用户关掉自动刷新就别偷偷再开）。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2pollGate = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /**
   * shouldPoll 判断此刻是否值得发起一次轮询。
   *
   * @param {object} s
   * @param {string} s.prefix  该轮询所属的路由前缀（如 '#/transfer'）
   * @param {string} s.hash    当前 location.hash
   * @param {boolean} s.hidden document.hidden（页面不可见）
   * @param {boolean} [s.enabled] 用户是否开着自动刷新（默认 true）
   * @returns {boolean}
   */
  function shouldPoll(s) {
    var st = s || {};
    if (st.enabled === false) { return false; }
    if (st.hidden === true) { return false; }
    var prefix = String(st.prefix || '');
    var hash = String(st.hash || '');
    if (!prefix) { return false; }
    return hash.indexOf(prefix) === 0;
  }

  /**
   * shouldRefreshOnVisible 判断「从隐藏恢复可见」时是否应**立即**补一次（而不是等下一个周期）。
   *
   * 为什么需要：暂停后台轮询后，用户切回来会看到过期数据（最长等 5s）。恢复可见时立刻
   * 补一次，既有"回到页面即最新"的体验，又不为后台买单。
   *
   * @param {object} s 同 shouldPoll
   * @param {boolean} s.wasHidden 之前是否处于隐藏态
   * @returns {boolean}
   */
  function shouldRefreshOnVisible(s) {
    var st = s || {};
    if (st.wasHidden !== true) { return false; }
    return shouldPoll(st);
  }

  return { shouldPoll: shouldPoll, shouldRefreshOnVisible: shouldRefreshOnVisible };
});
