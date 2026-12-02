// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 模态焦点陷阱 + 焦点恢复（唯一实现）。
//
// 为什么需要（2026-11-27）：v2 的模态（`#v2-confirm`、文件操作对话框）都带
// `role="dialog" aria-modal="true"`，但**没有焦点陷阱也没有焦点恢复**：
//   - 键盘用户按 Tab 会把焦点移到模态**背后**的页面（aria-modal 只是声明，不强制）；
//   - 关闭后焦点落回 `<body>`（读屏用户失去上下文，要重新从头 Tab）。
// 这两点是 WCAG 2.4.3（焦点顺序）/ 2.1.2（键盘陷阱反向要求：模态内应可控）的基本项。
//
// 设计要点：
//   - `trap(el)` 返回 `release()`；release 时**恢复**到打开前的 activeElement（若仍在文档里）；
//   - Tab/Shift+Tab 在模态内的可聚焦元素之间循环（首/尾回绕）；
//   - 只在**可聚焦且可见**的元素间循环（`disabled`/`hidden`/`display:none` 排除）——否则
//     焦点会跑到看不见的按钮上（比不陷阱更糟）。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2focusTrap = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** focusableSelector 是"可聚焦元素"的 CSS 选择器（不含 tabindex="-1"）。 */
  var FOCUSABLE = [
    'a[href]', 'button:not([disabled])', 'input:not([disabled]):not([type=hidden])',
    'select:not([disabled])', 'textarea:not([disabled])', '[tabindex]:not([tabindex="-1"])'
  ].join(',');

  /**
   * focusables 返回容器内**当前可见**的可聚焦元素（文档顺序）。
   * @param {HTMLElement} el
   * @returns {HTMLElement[]}
   */
  function focusables(el) {
    if (!el || !el.querySelectorAll) { return []; }
    var all = Array.prototype.slice.call(el.querySelectorAll(FOCUSABLE));
    return all.filter(function (n) {
      if (n.hidden) { return false; }
      if (n.getAttribute && n.getAttribute('aria-hidden') === 'true') { return false; }
      // 用 offsetParent 判断可见性（display:none 及其祖先为 none ⇒ null）；
      // position:fixed 的元素 offsetParent 也是 null ⇒ 额外用 getClientRects 兜底。
      if (n.offsetParent === null && n.getClientRects && n.getClientRects().length === 0) { return false; }
      return true;
    });
  }

  /**
   * nextIndex 计算循环焦点索引（纯函数，便于单测）。
   *
   * @param {number} cur 当前索引（-1 = 焦点不在容器内）
   * @param {number} count 可聚焦元素个数
   * @param {boolean} shift 是否 Shift+Tab（反向）
   * @returns {number} 目标索引（count<=0 时返回 -1）
   */
  function nextIndex(cur, count, shift) {
    if (count <= 0) { return -1; }
    if (cur < 0) { return shift ? count - 1 : 0; }
    var n = shift ? cur - 1 : cur + 1;
    if (n < 0) { return count - 1; }
    if (n >= count) { return 0; }
    return n;
  }

  /**
   * trap 在容器内建立焦点陷阱，返回 release()。
   *
   * @param {HTMLElement} el 模态容器（其内部可聚焦元素参与循环）
   * @param {Document} [doc] 便于测试注入
   * @returns {function()} 释放（移除监听 + 恢复焦点）
   */
  function trap(el, doc) {
    var d = doc || (typeof document !== 'undefined' ? document : null);
    if (!el || !d) { return function () {}; }
    var previous = d.activeElement;

    // ★ 必须监听**文档级** keydown，而不是容器级 `el`。
    //
    // 为什么：容器级监听只在「焦点已在容器内」时触发。浏览器原生 Tab 从**最后一个**
    // 可聚焦元素继续往后走时会跳到容器**外面**的第一个可聚焦元素 —— 那一刻焦点已不在
    // 容器内，容器级监听收不到事件 ⇒ 陷阱失效，焦点逃到背景页面。
    // 实测（修前）：设置面板内连按 Tab，第 13 次落到 `BODY`，第 14/15 次落到背景导航 `.nav`。
    //
    // 文档级 + `el.contains(d.activeElement)` 判断，才能真正做到「在容器内循环」。
    var onKey = function (e) {
      if (e.key !== 'Tab') { return; }
      if (!el.contains(d.activeElement)) { return; }   // 焦点不在本模态内 ⇒ 不干预
      var list = focusables(el);
      if (!list.length) {
        // 容器内没有可聚焦元素：把焦点留在容器上（避免逃到背后的页面）。
        e.preventDefault();
        return;
      }
      var cur = list.indexOf(d.activeElement);
      var idx = nextIndex(cur, list.length, e.shiftKey);
      if (idx < 0) { return; }
      e.preventDefault();
      list[idx].focus();
    };

    d.addEventListener('keydown', onKey, true);
    return function release() {
      d.removeEventListener('keydown', onKey, true);
      // 恢复到打开前的焦点（元素可能已被移除 ⇒ 检查 isConnected）。
      if (previous && previous.focus && previous.isConnected !== false) {
        try { previous.focus(); } catch (err) { /* 元素已不可聚焦：忽略 */ }
      }
    };
  }

  /**
   * auto 为**所有** `[aria-modal="true"]` 容器自动挂/卸焦点陷阱。
   *
   * 为什么需要它：`aria-modal="true"` 只是**声明**，浏览器不会强制。修前实测只有
   * `confirm.js` 与 `files-actions.js` 两个动态对话框真的调了 `trap()`，
   * 而 `settings` / `preview` / `cmdk` / `help` / `sync` / `grp` / `chain` **7 个静态
   * 模态一个都没挂** ⇒ Tab 一按就逃到背景页面（WCAG 2.4.3 失败）。
   *
   * 逐个 open() 里手写 trap 会再漏（已经有 7 个漏了）；改为**按声明自动挂**：
   * 监听 `hidden` / `style` 属性变化，容器变可见就挂、变隐藏就卸。
   *
   * @returns {function()} 停止监听
   */
  function auto(doc) {
    var d = doc || (typeof document !== 'undefined' ? document : null);
    if (!d || typeof MutationObserver === 'undefined') { return function () {}; }
    var active = Object.create(null);   // id/序号 → release()

    var keyOf = function (el, i) {
      return el.id || ('anon' + i);
    };
    // 可见性判定**不能用** `offsetParent`：`position: fixed` 的元素 offsetParent 恒为 null
    // （实测 `#v2-settings` 明明可见，offsetParent 仍是 null ⇒ auto() 永远认为它隐藏，
    //  陷阱从不挂上）。用 getClientRects()：有布局盒才算可见，与定位方式无关。
    var isVisible = function (el) {
      if (!el || el.hidden) { return false; }
      if (el.getClientRects && el.getClientRects().length === 0) { return false; }
      var cs = d.defaultView ? d.defaultView.getComputedStyle(el) : null;
      return !cs || (cs.display !== 'none' && cs.visibility !== 'hidden');
    };
    var sync = function () {
      var boxes = Array.prototype.slice.call(d.querySelectorAll('[aria-modal="true"]'));
      boxes.forEach(function (el, i) {
        var k = keyOf(el, i);
        var visible = isVisible(el);
        if (visible && !active[k]) {
          active[k] = trap(el, d);
        } else if (!visible && active[k]) {
          active[k]();
          delete active[k];
        }
      });
    };

    var mo = new MutationObserver(sync);
    mo.observe(d.body, {
      subtree: true,
      attributes: true,
      attributeFilter: ['hidden', 'style', 'class']
    });
    sync();
    return function stop() {
      mo.disconnect();
      Object.keys(active).forEach(function (k) { active[k](); });
      active = Object.create(null);
    };
  }

  return { trap: trap, focusables: focusables, nextIndex: nextIndex, FOCUSABLE: FOCUSABLE, auto: auto };
});
