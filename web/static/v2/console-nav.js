// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 控制台分区栏（**折叠式**，唯一实现）。
//
// 为什么改（2026-12-03 交互审计）：
//   ① 旧形态是 190px **常驻左栏** ⇒ 内容区少 204px，16 列以上的横表被迫横向滚动；
//   ② 13 个分区**平铺**且窄屏只能横滚 + 渐隐提示（治标：用户仍不知道右边还有几项）；
//   ③ 分区之间没有分组 —— 「卷 / 审计 / 配置 / Mesh」混在一列，扫读成本高。
//
// 新形态：一行「分区：当前项 ▾」按钮；点开后是**覆盖面板**（不挤压内容、不产生布局跳动），
// 面板内按 总览 / 业务 / 存储 / 健康 / 网络 / 设置 分组。
//
// 可访问性（`aria-expanded` 只是声明，必须真的能操作）：
//   · `aria-expanded` 与面板 `hidden` 严格同步；
//   · Esc 关闭并把焦点交还切换按钮；点击外部关闭；Tab 离开即关闭（面板不困住焦点）；
//   · ↑/↓/Home/End 在分区项之间移动焦点（面板内是纯按钮列表）。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2csNav = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  var TOGGLE_ID = 'v2-cs-nav-toggle';
  var NAV_ID = 'v2-cs-nav';
  var CUR_ID = 'v2-cs-cur';

  /** 分区 → 词典键（词典里是 `cs.<name>`；缺失时回落到按钮文本）。 */
  function labelKey(name) {
    return 'cs.' + name;
  }

  var st = { toggle: null, nav: null, cur: null, bound: false };

  function isOpen() {
    return !!(st.nav && !st.nav.hidden);
  }

  /** 当前分区名（`aria-current="page"` 的那一项；无则空串）。 */
  function currentName() {
    if (!st.nav) { return ''; }
    var b = st.nav.querySelector('[data-cs][aria-current="page"]');
    return b ? (b.getAttribute('data-cs') || '') : '';
  }

  /** 分区项（按 DOM 顺序，供键盘导航与测试使用）。 */
  function items() {
    if (!st.nav) { return []; }
    return Array.prototype.slice.call(st.nav.querySelectorAll('[data-cs]'));
  }

  /**
   * 分区项的显示文案：优先用词典（`cs.<name>`，随语言切换），
   * 词典缺失则取按钮已有文本（i18n 会重写它，因此同样跟随语言）。
   */
  function labelOf(name) {
    if (!name) { return ''; }
    var t = (typeof root !== 'undefined' && root.v2i18n && root.v2i18n.t) ? root.v2i18n.t(labelKey(name)) : '';
    if (t && t !== labelKey(name)) { return t; }
    var b = st.nav ? st.nav.querySelector('[data-cs="' + name + '"]') : null;
    if (b) { return (b.textContent || '').trim(); }
    return name;
  }

  /** 同步「当前分区」显示（切换分区/切语言都要调）。 */
  function syncCurrent(name) {
    var n = name || currentName();
    if (st.cur) { st.cur.textContent = labelOf(n); }
    // **不覆盖 aria-label**：按钮的可见文本已是「分区 <当前项>」，覆盖它会破坏
    // 「可见标签包含在无障碍名称里」（WCAG 2.5.3）；当前项也由面板里的
    // `aria-current="page"` 表达。
  }

  function focusFirst() {
    var list = items();
    if (!list.length) { return; }
    var cur = st.nav.querySelector('[data-cs][aria-current="page"]');
    (cur || list[0]).focus();
  }

  function open() {
    if (!st.nav || !st.toggle || isOpen()) { return; }
    st.nav.hidden = false;
    st.toggle.setAttribute('aria-expanded', 'true');
    focusFirst();
    document.addEventListener('keydown', onKeyDown, true);
    document.addEventListener('pointerdown', onPointerDown, true);
  }

  function close(refocus) {
    if (!st.nav || !st.toggle) { return; }
    if (isOpen()) {
      st.nav.hidden = true;
      st.toggle.setAttribute('aria-expanded', 'false');
      document.removeEventListener('keydown', onKeyDown, true);
      document.removeEventListener('pointerdown', onPointerDown, true);
    }
    if (refocus) { st.toggle.focus(); }
  }

  function toggle() {
    if (isOpen()) { close(true); } else { open(); }
  }

  function onKeyDown(e) {
    if (!isOpen()) { return; }
    if (e.key === 'Escape') {
      e.preventDefault();
      close(true);
      return;
    }
    var list = items();
    if (!list.length) { return; }
    var i = list.indexOf(document.activeElement);
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      (list[i + 1] || list[0]).focus();
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      (list[i - 1] || list[list.length - 1]).focus();
    } else if (e.key === 'Home') {
      e.preventDefault();
      list[0].focus();
    } else if (e.key === 'End') {
      e.preventDefault();
      list[list.length - 1].focus();
    } else if (e.key === 'Tab') {
      // 面板是浮层：Tab 离开即收起（不把用户困在浮层里，也不让它悬空遮挡内容）。
      close(false);
    }
  }

  function onPointerDown(e) {
    if (!isOpen()) { return; }
    var t = e.target;
    if (st.nav.contains(t) || (st.toggle && st.toggle.contains(t))) { return; }
    close(false);
  }

  function init() {
    if (st.bound) { return; }
    var t = document.getElementById(TOGGLE_ID);
    var n = document.getElementById(NAV_ID);
    if (!t || !n) { return; }
    st.bound = true;
    st.toggle = t;
    st.nav = n;
    st.cur = document.getElementById(CUR_ID);
    if (n.hidden !== true) { n.hidden = true; }   // 默认收起（HTML 已写 hidden，这里兜底）
    t.setAttribute('aria-expanded', 'false');
    t.addEventListener('click', function (e) {
      e.preventDefault();
      toggle();
    });
    // 分区项被点击后由 console.js 的 setPane → syncCurrent 收起面板（单一收口）。
    syncCurrent();
  }

  if (typeof document !== 'undefined') {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', init);
    } else {
      init();
    }
    // 切语言后「当前分区」标签要重新取词典（i18n 会重写分区按钮文本，但切换按钮里的
    // 当前项是**独立节点**，不归 applyTexts 管 ⇒ 必须自己跟着语言走）。
    if (typeof window !== 'undefined' && window.addEventListener) {
      window.addEventListener('v2:lang', function () { syncCurrent(); });
    }
  }

  return {
    init: init,
    open: open,
    close: close,
    toggle: toggle,
    isOpen: isOpen,
    currentName: currentName,
    items: items,
    labelOf: labelOf,
    labelKey: labelKey,
    syncCurrent: syncCurrent,
    TOGGLE_ID: TOGGLE_ID,
    NAV_ID: NAV_ID,
    CUR_ID: CUR_ID
  };
});
