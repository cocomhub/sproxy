// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 分区左栏（**唯一实现**，控制台与系统两域共用）。
//
// 历史（2026-12-07 重构，用户明示）：
//   ① 最初是 190px **常驻左栏** ⇒ 内容区少 204px，16 列以上的横表被迫横向滚动；
//   ② 后来改成「☰ 分区 ▾」**下拉浮层** ⇒ 13 项藏在一次点击后面、浮层遮挡内容、键盘只能靠 Alt 键猜；
//   ③ 现在改为**可折叠左栏**（展开 216px / 折叠 56px 图标栏，状态记忆）：
//      宽表可折叠拿回全部宽度；窄屏（<900px）自动变**抽屉**（遮罩 + 焦点陷阱 + Esc 归还焦点）。
//
// 信息架构（同批改动）：顶层拆成「控制台（运营）」与「系统（基础设施）」两域，每域一个左栏。
//
// 可访问性：
//   · roving tabindex —— 整条栏只有 1 个 Tab 停留点（当前项），↑/↓/Home/End 移动，Enter/Space 激活；
//   · `aria-current="page"` 标记当前项；折叠按钮 `aria-expanded` 与折叠态同步；
//   · 抽屉：`aria-expanded` + 遮罩 + 焦点陷阱 + Esc 关闭并归还焦点。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2sectionRail = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  var COLLAPSE_KEY = 'sproxy_v2_rail'; // 'collapsed' | 'expanded'
  var NARROW = '(max-width: 899px)';
  var WIDE_DEFAULT = '(min-width: 1280px)';

  var DOMAINS = [
    { nav: 'v2-cs-nav', toggle: 'v2-cs-nav-toggle', cur: 'v2-cs-cur', collapse: 'v2-cs-rail-collapse', back: 'v2-cs-nav-back' },
    { nav: 'v2-sys-nav', toggle: 'v2-sys-nav-toggle', cur: 'v2-sys-cur', collapse: 'v2-sys-rail-collapse', back: 'v2-sys-nav-back' }
  ];

  var st = { bound: false, openDomain: null, trap: null };

  /** DOM 小工具：唯一实现在 v2/dom.js（视图不得各写一份 el）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) {
    return (typeof document !== 'undefined') ? document.getElementById(id) : null;
  };

  function narrow() {
    return !!(typeof window !== 'undefined' && window.matchMedia && window.matchMedia(NARROW).matches);
  }

  function shellOf(nav) {
    return (nav && nav.closest) ? nav.closest('.section-shell') : null;
  }

  function itemsOf(nav) {
    return nav ? Array.prototype.slice.call(nav.querySelectorAll('[data-cs]')) : [];
  }

  /** isCollapsed 读当前折叠态（根部属性，两域共享同一偏好）。 */
  function isCollapsed() {
    return !!(typeof document !== 'undefined' &&
      document.documentElement.getAttribute('data-rail-collapsed') === 'true');
  }

  /** setCollapsed 应用折叠态并（可选）记忆；窄屏不写偏好（抽屉形态与折叠无关）。 */
  function setCollapsed(v, persist) {
    if (typeof document === 'undefined') { return; }
    document.documentElement.setAttribute('data-rail-collapsed', v ? 'true' : 'false');
    DOMAINS.forEach(function (d) {
      var b = el(d.collapse);
      if (!b) { return; }
      b.setAttribute('aria-expanded', v ? 'false' : 'true');
      // 可访问名必须来自 aria-label：按钮可见文本只是一个箭头字形（«/»），
      // 读屏会念出符号或干脆没有名字（实测 aria-label 缺失）。
      b.setAttribute('aria-label', v ? '\u5c55\u5f00\u4fa7\u680f' : '\u6536\u8d77\u4fa7\u680f');
      b.setAttribute('title', v ? '\u5c55\u5f00\u4fa7\u680f' : '\u6536\u8d77\u4fa7\u680f');
      // 字形方向必须跟随状态：折叠后仍显示「«」会让用户以为点了会更窄。
      b.textContent = v ? '\u00bb' : '\u00ab';
    });
    if (persist) {
      try { localStorage.setItem(COLLAPSE_KEY, v ? 'collapsed' : 'expanded'); } catch (e) { /* 忽略 */ }
    }
  }

  /** applyDefaultCollapse 首次加载时决定折叠态（有记忆则用记忆）。 */
  function applyDefaultCollapse() {
    var saved = null;
    try { saved = localStorage.getItem(COLLAPSE_KEY); } catch (e) { saved = null; }
    if (saved === 'collapsed' || saved === 'expanded') { setCollapsed(saved === 'collapsed', false); return; }
    var wide = !!(typeof window !== 'undefined' && window.matchMedia && window.matchMedia(WIDE_DEFAULT).matches);
    setCollapsed(!wide, false);
  }

  /** refreshTabStops roving tabindex：只有当前项（无则首项）可 Tab 到达。 */
  function refreshTabStops(nav) {
    var items = itemsOf(nav);
    if (!items.length) { return; }
    var cur = items.filter(function (b) { return b.getAttribute('aria-current') === 'page'; })[0] || items[0];
    items.forEach(function (b) { b.setAttribute('tabindex', b === cur ? '0' : '-1'); });
  }

  function moveFocus(nav, delta) {
    var items = itemsOf(nav);
    if (!items.length) { return; }
    var i = items.indexOf(document.activeElement);
    var n = (i < 0) ? (delta > 0 ? 0 : items.length - 1) : (((i + delta) % items.length) + items.length) % items.length;
    items[n].focus();
  }

  /**
   * syncRailInert 维护分区左栏的 `inert`（仅窄屏抽屉形态）。
   *
   * 为什么需要（2026-12-11 实测）：≤899px 时左栏用 `transform: translateX(-100%)` 移出屏幕，
   * 但 **transform 不影响 Tab 序列** ⇒ 关闭状态下按 Tab 会走进 x≈-288 的不可见按钮，
   * 视觉上「焦点消失了」。窄屏关闭态加 `inert`（与文件/卷抽屉同一契约），
   * 桌面态左栏常驻可聚焦 ⇒ 必须移除 inert。
   */
  function syncRailInert() {
    var isNarrow = narrow();
    DOMAINS.forEach(function (d) {
      var nav = el(d.nav);
      if (!nav) { return; }
      var open = st.openDomain === d;
      if (isNarrow && !open) { nav.setAttribute('inert', ''); }
      else { nav.removeAttribute('inert'); }
    });
  }

  function openDrawer(domain) {
    var nav = el(domain.nav);
    var shell = shellOf(nav);
    var back = el(domain.back);
    var toggle = el(domain.toggle);
    if (!nav || !shell) { return; }
    shell.setAttribute('data-rail-open', 'true');
    if (back) { back.hidden = false; }
    if (toggle) { toggle.setAttribute('aria-expanded', 'true'); }
    st.openDomain = domain;
    syncRailInert();   // 打开 = 解除 inert（**必须在 `st.openDomain` 之后**：它就是判定依据，且要早于 focus）
    var items = itemsOf(nav);
    var cur = items.filter(function (b) { return b.getAttribute('aria-current') === 'page'; })[0];
    if (cur) { cur.focus(); }
    if (window.v2focusTrap && window.v2focusTrap.trap) { st.trap = window.v2focusTrap.trap(nav); }
  }

  function closeDrawer(restoreFocus) {
    var d = st.openDomain;
    if (!d) { return; }
    var nav = el(d.nav);
    var shell = shellOf(nav);
    var back = el(d.back);
    var toggle = el(d.toggle);
    if (shell) { shell.setAttribute('data-rail-open', 'false'); }
    if (back) { back.hidden = true; }
    if (toggle) { toggle.setAttribute('aria-expanded', 'false'); }
    if (st.trap) { st.trap(); st.trap = null; }   // 先释放陷阱：焦点已还给触发按钮
    st.openDomain = null;
    // 再 inert（判定依据已清空）：顺序反过来焦点会被丢到 body。
    syncRailInert();
    if (restoreFocus && toggle) { toggle.focus(); }
  }

  /** isOpen 抽屉是否打开（桌面恒为 false）。 */
  function isOpen() { return !!st.openDomain; }

  /** close 关闭抽屉（`restoreFocus=false` 用于切换分区后收起）。 */
  function close(restoreFocus) { closeDrawer(restoreFocus !== false); }

  /** syncCurLabel 把「当前分区」标签同步成本域当前项的左栏文本（语言切换后也要重放）。 */
  function syncCurLabel() {
    DOMAINS.forEach(function (d) {
      var nav = el(d.nav);
      var cur = el(d.cur);
      if (!nav || !cur) { return; }
      var items = itemsOf(nav);
      var active = items.filter(function (b) { return b.getAttribute('aria-current') === 'page'; })[0];
      if (!active) { return; }
      var txt = active.querySelector('.rail-txt');
      cur.textContent = txt ? txt.textContent : active.textContent;
    });
  }

  /** syncCurrent 更新当前项高亮与「当前：X」标签（切换分区后调用）。 */
  function syncCurrent(name) {
    DOMAINS.forEach(function (d) {
      var nav = el(d.nav);
      if (!nav) { return; }
      var items = itemsOf(nav);
      items.forEach(function (b) {
        if (b.getAttribute('data-cs') === name) { b.setAttribute('aria-current', 'page'); }
        else { b.removeAttribute('aria-current'); }
      });
      refreshTabStops(nav);
      var cur = el(d.cur);
      var label = items.filter(function (b) { return b.getAttribute('data-cs') === name; })[0];
      if (cur && label) {
        var txt = label.querySelector('.rail-txt');
        cur.textContent = txt ? txt.textContent : label.textContent;
      }
    });
  }

  /** sectionOrder 当前域的分区名（DOM 顺序）—— keyboard.js 的 Alt 键用它。 */
  function sectionOrder() {
    var h = (typeof window !== 'undefined' && window.location.hash) ? window.location.hash : '';
    var d = h.indexOf('#/system') === 0 ? DOMAINS[1] : DOMAINS[0];
    var nav = el(d.nav);
    return itemsOf(nav).map(function (b) { return b.getAttribute('data-cs'); });
  }

  function bindDomain(d) {
    var nav = el(d.nav);
    var toggle = el(d.toggle);
    var collapse = el(d.collapse);
    var back = el(d.back);
    if (nav) {
      refreshTabStops(nav);
      nav.addEventListener('keydown', function (e) {
        if (e.key === 'ArrowDown') { e.preventDefault(); moveFocus(nav, 1); return; }
        if (e.key === 'ArrowUp') { e.preventDefault(); moveFocus(nav, -1); return; }
        if (e.key === 'Home') { e.preventDefault(); var items = itemsOf(nav); if (items[0]) { items[0].focus(); } return; }
        if (e.key === 'End') { e.preventDefault(); var all = itemsOf(nav); if (all.length) { all[all.length - 1].focus(); } return; }
        if (e.key === 'ArrowLeft') { e.preventDefault(); setCollapsed(true, true); return; }
        if (e.key === 'ArrowRight') { e.preventDefault(); setCollapsed(false, true); return; }
      });
      // 点项后：窄屏收起抽屉（桌面左栏常驻，不需要收起）。
      nav.addEventListener('click', function (e) {
        var b = (e.target && e.target.closest) ? e.target.closest('[data-cs]') : null;
        if (b && narrow()) { closeDrawer(false); }
      });
    }
    if (toggle) {
      toggle.addEventListener('click', function () {
        if (isOpen()) { closeDrawer(true); } else { openDrawer(d); }
      });
    }
    if (collapse) {
      collapse.addEventListener('click', function () { setCollapsed(!isCollapsed(), true); });
    }
    if (back) {
      back.addEventListener('click', function () { closeDrawer(true); });
    }
  }

  function init() {
    if (st.bound) { return; }
    st.bound = true;
    applyDefaultCollapse();
    DOMAINS.forEach(bindDomain);
    if (typeof document !== 'undefined') {
      document.addEventListener('keydown', function (e) {
        if (e.key !== 'Escape' || !isOpen()) { return; }
        e.preventDefault();
        closeDrawer(true);
      });
    }
    if (typeof window !== 'undefined') {
      // 语言切换后重放「当前分区」标签（它是 JS 写的，不归 applyTexts 管）。
      window.addEventListener('v2:lang', syncCurLabel);
    }
    if (typeof window !== 'undefined' && window.matchMedia) {
      var mq = window.matchMedia(NARROW);
      syncRailInert();   // 首帧：窄屏关闭态 = inert
      var onMQ = function () {
        if (!mq.matches) { closeDrawer(false); }
        syncRailInert();   // 跨断点（旋屏/改窗口）时重算：桌面常驻可聚焦、窄屏关闭不可聚焦
      };
      if (mq.addEventListener) { mq.addEventListener('change', onMQ); } else if (mq.addListener) { mq.addListener(onMQ); }
    }
  }

  // 自举：视图脚本加载后立即绑定（此前由旧实现自调 init —— 漏了这一步左栏就「看得见、点不动」）。
  if (typeof document !== 'undefined') {
    if (document.readyState === 'loading') { document.addEventListener('DOMContentLoaded', init); }
    else { init(); }
  }

  return {
    init: init,
    syncCurrent: syncCurrent,
    close: close,
    isOpen: isOpen,
    toggle: function () { if (isOpen()) { closeDrawer(true); } else { openDrawer(DOMAINS[0]); } },
    sectionOrder: sectionOrder,
    setCollapsed: setCollapsed,
    isCollapsed: isCollapsed
  };
});
