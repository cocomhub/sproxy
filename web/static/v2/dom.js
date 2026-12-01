// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// DOM 小工具（`v2dom`）—— **唯一实现**，视图不再各自复制。
//
// 背景（2026-11-30，同类重复实现第 5 次）：`function el(id) { return document.getElementById(id); }`
// 在 **22 个视图**里各写了一份，`enc(s)`（encodeURIComponent）4 份，`pct()` 3 份，
// 每个视图的 `banner()` 包装（12 份）也各自带一份「无 v2banner 时的内联降级」。
//
// 代价（都实际发生过）：
//   - 改一处判据（例如「元素不存在时返回 null 还是抛错」）要改 22 处；
//   - 12 份 banner 降级体各自演化，其中若干在 #1399 的 title 透传改造里被漏掉；
//   - 单个视图无法在 node 里测（要 mock document）。
//
// 分层：本模块是 **L0b（浏览器纯工具）** —— 允许用 `document`，但**不得依赖任何其它工具全局**。
// 唯一例外是 `bannerOf()`：它**经 `v2util.dep('banner')` 取渲染实现**（不直连 `window.v2banner`），
// 取不到时降级为「只写文本」，仍然可用。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2dom = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** 取全局对象（调用时解析，便于 node 侧注入）。 */
  function g() {
    if (typeof window !== 'undefined' && window) { return window; }
    if (typeof globalThis !== 'undefined' && globalThis) { return globalThis; }
    return null;
  }

  /** 按 id 取元素（不存在 ⇒ null，不抛错：视图切换期间元素可能尚未渲染）。 */
  function el(id) {
    var w = g();
    if (!w || !w.document) { return null; }
    return w.document.getElementById(id);
  }

  /** 选择一个元素（selector 无效 ⇒ null）。 */
  function sel(selector) {
    var w = g();
    if (!w || !w.document) { return null; }
    return w.document.querySelector(selector);
  }

  /** 选择全部（返回真数组，避免 NodeList 的 forEach 兼容问题）。 */
  function all(selector, scope) {
    var w = g();
    if (!w || !w.document) { return []; }
    var root2 = scope || w.document;
    return Array.prototype.slice.call(root2.querySelectorAll(selector));
  }

  /** URL 编码（query 参数用；null/undefined ⇒ 空串）。 */
  function enc(s) {
    return encodeURIComponent(String(s == null ? '' : s));
  }

  /** 百分比（分母 <= 0 ⇒ null，调用方据此不渲染进度）。 */
  function pct(used, total) {
    if (!(total > 0)) { return null; }
    return Math.min(100, Math.round((used / total) * 100));
  }

  /**
   * 绑定一个状态横幅，返回 `show(text, kind, tech)`。
   *
   * 12 个视图原来各自写一份 `banner()`（含无 v2banner 时的内联降级体）。现在只剩这一个实现：
   * 渲染经 `v2util.dep('banner')`（唯一渲染实现 `v2/banner.js`），未装配时降级为直接写文本。
   *
   * @param {string} boxId 横幅元素 id（各视图自己的 `#v2-xx-state`）
   * @param {{kindMap?:Object<string,string>}} [opts] kindMap：视图侧 kind 名 → banner 的 kind
   *   （例如有的视图用 `'error'` 表示警告样式：`{error:'warn'}`）
   * @returns {function(string, string=, string=): void}
   */
  function bannerOf(boxId, opts) {
    var o = opts || {};
    var kindMap = o.kindMap || {};
    return function show(text, kind, tech) {
      var box = el(boxId);
      if (!box) { return; }
      var k = kindMap[kind] || kind;
      var u = g() ? g().v2util : null;
      var b = u ? u.dep('banner') : null;
      if (b && b.show) { b.show(box, text, { kind: k, tech: tech }); return; }
      // 降级：只写文本（保留「可见性」这一核心语义）。
      box.hidden = !text;
      box.className = 'banner' + (k === 'warn' ? ' banner-warn' : '');
      box.textContent = text || '';
    };
  }

  return { el: el, sel: sel, all: all, enc: enc, pct: pct, bannerOf: bannerOf };
});
