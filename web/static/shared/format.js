// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// shared/format.js —— 前端共用的展示格式化（**单一事实源**）。
//
// 历史背景：`app-render.js` / `quota-format.js` / `user-volumes.js` 各有一份
// formatSize（精度/上限不同）。本模块是 v2 及后续新代码的唯一实现：
//   - 2 位小数（B 档取整）、支持到 PB；
//   - formatTime 接受 UnixNano（服务端 mod_time 形态）与毫秒时间戳。
// 旧模块暂不强制迁移（改显示精度会影响旧页快照），在旧页下线批次统一收编。
//
// UMD：浏览器挂 `sharedFormat`，Node 可 require。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.sharedFormat = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  var UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];

  /** 人类可读大小；null/负数/非法 → '—'（0 → '0 B'）。 */
  function formatSize(n) {
    if (n == null) { return '—'; }
    var v = Number(n);
    if (!isFinite(v) || v < 0) { return '—'; }
    if (v === 0) { return '0 B'; }
    var i = 0;
    while (v >= 1024 && i < UNITS.length - 1) { v /= 1024; i += 1; }
    return (i === 0 ? String(Math.round(v)) : v.toFixed(2)) + ' ' + UNITS[i];
  }

  /**
   * 容量展示：<=0（含 null/未设置）表示**不限**，不能渲染成 `0 B`
   * （`0 B` 会被读成「容量已满/零容量」，与服务端 `capacity=0 ⇒ 不限` 的语义相反）。
   */
  function formatCapacity(n) {
    var v = Number(n);
    if (n == null || !isFinite(v) || v <= 0) { return '不限'; }
    return formatSize(v);
  }

  /**
   * formatUsage 卷「已用」文案（唯一实现，两处卷表共用）。
   *
   * 语义（读面契约）：`usage_known=false` ⇒ 该卷**没有任何权威用量来源** ⇒ 显示「未知」，
   * **绝不显示 0 B**（0 B 读作"空卷"，与"没统计"相反）。已知时给出 `大小 · 百分比`（容量不限则无百分比）。
   *
   * @param {number} used 已用字节
   * @param {number} capacity 容量（<=0 = 不限）
   * @param {boolean} [usageKnown] 默认 true
   * @returns {string}
   */
  function formatUsage(used, capacity, usageKnown) {
    if (usageKnown === false) { return '未知'; }
    var cap = Number(capacity);
    var u = Number(used);
    var text = formatSize(u);
    var p = (isFinite(cap) && cap > 0 && isFinite(u)) ? Math.round((u / cap) * 100) : null;
    return text + (p == null ? '' : ' · ' + p + '%');
  }

  /**
   * formatTime 时间戳 → 本地时间（自动识别 UnixNano / 毫秒；0/非法 → '—'）。
   *
   * 显示规则（2026-12-07，人工使用体验）：**当年**只显示 `MM-DD HH:mm`（列表里足够、且省宽度），
   * **跨年**必须带年份 `YYYY-MM-DD HH:mm` —— 此前一律省年份，归档里几年前的视频/日志都显示
   * 「11-24 09:05」，用户无法判断是哪一年（截图/对比时尤其容易误读）。
   *
   * @param {number|string} ts 时间戳（纳秒或毫秒）
   * @param {number} [nowMs] 「现在」（仅测试注入；默认 Date.now()）
   */
  function formatTime(ts, nowMs) {
    var v = Number(ts);
    if (!isFinite(v) || v <= 0) { return '—'; }
    var ms = v > 1e15 ? Math.floor(v / 1e6) : v; // > 1e15 视为纳秒
    var d = new Date(ms);
    if (isNaN(d.getTime())) { return '—'; }
    var p = function (x) { return x < 10 ? '0' + x : String(x); };
    var hm = p(d.getHours()) + ':' + p(d.getMinutes());
    var now = (nowMs == null) ? Date.now() : Number(nowMs);
    var thisYear = new Date(isFinite(now) ? now : Date.now()).getFullYear();
    var md = p(d.getMonth() + 1) + '-' + p(d.getDate());
    if (d.getFullYear() !== thisYear) {
      return d.getFullYear() + '-' + md + ' ' + hm;
    }
    return md + ' ' + hm;
  }

  /**
   * 时长（毫秒）→ 人类可读（`3 天 4 小时` / `12 分钟` / `45 秒`）。
   *
   * 用途：「这问题存在多久了」「下次重试还有多久」。**不显示具体日期**而是显示时长，
   * 因为用户真正要判断的是「这是新问题还是老问题」。
   * 负数/非数 ⇒ `—`（不编造）。
   */
  function formatDuration(ms) {
    var v = Number(ms);
    if (!isFinite(v) || v < 0) { return '—'; }
    var sec = Math.floor(v / 1000);
    if (sec < 60) { return sec + ' 秒'; }
    var min = Math.floor(sec / 60);
    if (min < 60) { return min + ' 分钟'; }
    var hour = Math.floor(min / 60);
    if (hour < 24) { return hour + ' 小时 ' + (min % 60) + ' 分钟'; }
    var day = Math.floor(hour / 24);
    return day + ' 天 ' + (hour % 24) + ' 小时';
  }

  return { formatSize: formatSize, formatCapacity: formatCapacity, formatUsage: formatUsage,
    formatTime: formatTime, formatDuration: formatDuration };
});
