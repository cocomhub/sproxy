// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 计数/数量展示的**三态语义**（`v2count`）—— 唯一实现。
//
// 动机（2026-11-30，与「假空态」同一族）：
//   本仓 UI 大量用「徽标数字」「已加载 N / 共 M 条」「筛选后 N 条」表达数量，但只有
//   「有值 / 无值」两态，于是 **「未知」被显示成「0」**：
//
//	· 侧栏徽标初始/加载失败时设为 null ⇒ **徽标消失** ⇒ 用户读成「0 个文件」，
//	  而实际是「还没加载」或「加载失败了」；
//	· 分页在没有 total 时显示「N 条」⇒ 用户读成总数，实际只是**已加载**的那些。
//
// 正确语义是三态：
//   数量未知（加载中/失败/未请求）→ **不展示数字**（徽标隐藏 / 文案说「已加载 N 条」）
//   已知且为 0                    → 展示 0
//   已知且 > 0                    → 展示数值（大数折叠 99+）
//
// 本模块只产出**纯数据**（`{kind, text, title, show}`），由视图决定怎么渲染。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2count = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /**
   * 额度徽标：`n === null/undefined/负数/非数` ⇒ 未知（hide）。
   *
   * @param {*} n 数量；`null`/`undefined` 表示**未知**（不是 0！）
   * @param {{max?:number, kind?:string}} [opts] max：超过则折叠为 `N+`（默认 99）
   * @returns {{kind:'unknown'|'known', text:string, title:string, show:boolean}}
   */
  function badge(n, opts) {
    var o = opts || {};
    var cap = Number(o.max) > 0 ? Number(o.max) : 99;
    if (n === null || n === undefined || n === '') {
      return { kind: 'unknown', text: '', title: unknownTitle(o.kind), show: false };
    }
    var v = Number(n);
    if (!isFinite(v) || v < 0) {
      return { kind: 'unknown', text: '', title: unknownTitle(o.kind), show: false };
    }
    v = Math.floor(v);
    return {
      kind: 'known',
      text: v > cap ? (cap + '+') : String(v),
      // 悬停给出精确值（折叠会丢信息）。
      title: v > cap ? (v + ' 个') : '',
      show: true
    };
  }

  /** 未知时的提示（说明「为什么没有数字」，而不是让用户猜）。 */
  function unknownTitle(kind) {
    var k = String(kind || '');
    if (k === 'files') { return '文件数尚未加载'; }
    if (k === 'transfer') { return '任务数尚未加载'; }
    if (k === 'trash') { return '回收站数量尚未加载'; }
    return '数量尚未加载';
  }

  /**
   * 「已加载 / 共 N」文案（分页用）。
   *
   * @param {{loaded?:number, total?:number, hasTotal?:boolean}} meta
   * @returns {{text:string, title:string}} title 说明「是否全部加载」
   */
  function loaded(meta) {
    var m = meta || {};
    var n = Number(m.loaded) || 0;
    var totalKnown = m.hasTotal === true && isFinite(Number(m.total)) && Number(m.total) >= n;
    if (!totalKnown) {
      // **不能**只写「N 条」——那会被读成总数。
      return {
        text: '已加载 ' + n + ' 条',
        title: '未获取到总数：当前只显示已加载的 ' + n + ' 条'
      };
    }
    var total = Number(m.total);
    return {
      text: '已加载 ' + n + ' / 共 ' + total + ' 条',
      title: n < total ? ('还有 ' + (total - n) + ' 条未加载') : '已全部加载'
    };
  }

  /**
   * 筛选后的计数：**只反映已加载子集**时必须显式标注（否则是新的假数据）。
   *
   * @param {{count:number, meta:{hasTotal:boolean, loaded:number, total:number}}} s
   * @returns {{text:string, title:string}}
   */
  function filtered(s) {
    var st = s || {};
    var n = Number(st.count) || 0;
    var m = st.meta || {};
    var partial = m.hasTotal !== true || (Number(m.loaded) || 0) < (Number(m.total) || 0);
    if (!partial) { return { text: String(n), title: '' }; }
    return {
      text: n + '+',
      title: '仅统计已加载的 ' + (Number(m.loaded) || 0) + ' 条；未加载的未计入'
    };
  }

  return { badge: badge, loaded: loaded, filtered: filtered, unknownTitle: unknownTitle };
});
