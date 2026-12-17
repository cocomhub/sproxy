// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 壳层（P0）：路由解析、主题决策、导航渲染。
// 纯函数与 DOM 分离：Node 下可 require 做单测，浏览器下自执行初始化。
'use strict';

(function () {
  var ROUTES = ['files', 'transfer', 'trash', 'console', 'system'];
  var DEFAULT_ROUTE = 'files';
  var THEMES = ['light', 'dark'];
  var THEME_KEY = 'sproxy_v2_theme';

  /** 解析 hash/路径为合法路由；未知或空一律回落 files。 */
  function parseRoute(hash) {
    if (!hash) { return DEFAULT_ROUTE; }
    // 先去掉 query（`#/transfer?q=x`）：任务筛选项挂在传输页 hash 上，带 `?` 会被当成非法路由。
    var raw = String(hash).split('?')[0].replace(/^#/, '').replace(/^\//, '').replace(/\/+$/, '');
    if (!raw) { return DEFAULT_ROUTE; }
    var name = raw.split('/')[0];
    return ROUTES.indexOf(name) === -1 ? DEFAULT_ROUTE : name;
  }

  /** 路由 → hash 链接。 */
  function routeHref(name) {
    return '#/' + (ROUTES.indexOf(name) === -1 ? DEFAULT_ROUTE : name);
  }

  /** 侧栏导航项（与 index.html 的 `.rail` 实际渲染保持一致；测试用这份断言分组与入口）。
   *  注意：**渲染的真源是 index.html 的静态 DOM**（本函数不参与渲染）。此前这里写成
   *  「4 项 / 控制台归『系统』」，与真实侧栏（5 项 / 控制台与系统同属『运维』）漂移，
   *  改这里不会改到页面 —— 属误导性注释，2026-12-17 对齐。 */
  function navItems() {
    return [
      { group: '工作区', id: 'files', label: '文件' },
      { group: '工作区', id: 'transfer', label: '传输' },
      { group: '工作区', id: 'trash', label: '回收站' },
      { group: '运维', id: 'console', label: '控制台' },
      { group: '运维', id: 'system', label: '系统' }
    ];
  }

  /** 主题决策：显式 saved 优先，否则跟随系统。 */
  function resolveTheme(saved, prefersDark) {
    if (THEMES.indexOf(saved) !== -1) { return saved; }
    return prefersDark ? 'dark' : 'light';
  }

  // 副标题只放**静态、恒真**的说明；任何计数由视图通过 `v2:subtitle` 事件实时写入
  // （此前写死「3 个进行中」「保留 30 天」，与实际状态无关，属假数据）。
  var TITLES = {
    files: ['文件', '/ 全部卷'],
    transfer: ['传输', '/ 云端任务与任务组'],
    trash: ['回收站', '/ 可恢复已删除文件'],
    console: ['控制台', '/ 概览'],
    system: ['系统', '/ 基础设施']
  };

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {
      ROUTES: ROUTES,
      DEFAULT_ROUTE: DEFAULT_ROUTE,
      parseRoute: parseRoute,
      routeHref: routeHref,
      navItems: navItems,
      resolveTheme: resolveTheme,
      TITLES: TITLES
    };
  }

  if (typeof document === 'undefined') { return; }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  function applyTheme(theme) {
    document.documentElement.setAttribute('data-theme', theme);
    try { localStorage.setItem(THEME_KEY, theme); } catch (e) { /* 隐私模式忽略 */ }
    // 切换按钮的 `aria-label` 描述「按下去会变成什么」⇒ 状态变了必须重算，
    // 否则读屏会一直说「切换到暗色主题」（即使已经是暗色）。
    if (window.v2i18n && window.v2i18n.applyAttrs) { window.v2i18n.applyAttrs(); }
  }

  // lastAnnouncedRoute：上一次播报过的分区（避免同一分区内的子路径变化重复播报）。
  var lastAnnouncedRoute = null;

  var lastFocusRoute = null;

  /**
   * restoreFocusOnRoute 在**路由切换**后把焦点交给新内容（2026-12-11 实测）。
   *
   * 为什么需要：v2 是单页应用，切路由只是 `[data-panel]` 的 hidden 切换 —— 键盘用户按
   * `g f` / `g c` / `Alt+1…9` / 命令面板跳转时，焦点所在的旧面板被隐藏，焦点掉回 `<body>`，
   * 下一次 Tab 又从文档开头（skip-link → 顶栏）重来，等于「位置被重置」。
   *
   * 只在**焦点确实丢了**（落在 body 或已隐藏面板内）时接管：鼠标点击导航时 activeElement
   * 是那个导航按钮（仍可见）⇒ 不抢焦点（否则鼠标用户会看到假焦点环）。
   */
  function restoreFocusOnRoute(route) {
    if (lastFocusRoute === null) { lastFocusRoute = route; return; }   // 首屏不抢焦点
    if (lastFocusRoute === route) { return; }
    lastFocusRoute = route;
    var ae = document.activeElement;
    var lost = !ae || ae === document.body || (ae.closest && ae.closest('[data-panel][hidden]'));
    if (!lost) { return; }
    var dom = (typeof window !== 'undefined') ? window.v2dom : null;
    var title = el('v2-title');
    if (title && dom && dom.focusRegion) { dom.focusRegion(title); }
  }

  function renderRoute() {
    var route = parseRoute(window.location.hash);
    Array.prototype.forEach.call(document.querySelectorAll('[data-route]'), function (node) {
      var active = node.getAttribute('data-route') === route;
      node.setAttribute('aria-current', active ? 'page' : 'false');
      if (!active) { node.removeAttribute('aria-current'); }
    });
    Array.prototype.forEach.call(document.querySelectorAll('[data-panel]'), function (panel) {
      panel.hidden = panel.getAttribute('data-panel') !== route;
    });
    var t = TITLES[route] || TITLES[DEFAULT_ROUTE];
    // 标题/副标题优先用词典（当前语言）：TITLES 里是**中文常量**，英文模式下导航会把它写回去
    // （实测：切到英文后点导航，H1 与标签页标题又变成中文，靠 MutationObserver 才把 H1 救回来，
    //  但 document.title 没人重设 ⇒ 标签页一直是中文）。
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    var tr = (I && I.t) ? (I.t('title.' + route) || t[0]) : t[0];
    var sr = (I && I.t) ? (I.t('subtitle.' + route) || t[1]) : t[1];
    var title = el('v2-title');
    var sub = el('v2-subtitle');
    if (title) { title.textContent = tr; }
    if (sub) {
      // 控制台 / 系统的副标题由 `console.js` 写入「域 / 分区」（当前分区）——
      // 壳层不得用静态「/ 概览」覆盖（实测：深链 `#/console/shares` 加载后副标题写着「/ 概览」，
      // 与当前分区矛盾）。其余路由仍由壳层写静态副标题并清掉上一页的动态计数。
      var paneOwned = (route === 'console' || route === 'system');
      if (!paneOwned) {
        sub.textContent = t[1];
        // 换路由 ⇒ 回到静态副标题（清掉上一页视图写入的动态计数）。
        delete sub.dataset.dynamic;
      } else if (sub.dataset.dynamic !== '1') {
        // 首帧兜底：console.js 还没跑过时先给静态值，之后由它覆盖成具体分区。
        sub.textContent = sr;
      }
      sub.dataset.route = route;
    }
    document.title = tr + ' · sproxy v2';
    // 分区切换要**播报给读屏**（2026-12-07，人工使用体验）：v2 是单页应用，切换分区只是切面板，
    // 页面焦点与文档都没变 ⇒ 读屏用户按了导航键之后没有任何反馈（WCAG 3.3.1/4.1.3 的常见缺口）。
    // 用已有的 `#v2-live`（role=status aria-live=polite）；首屏不播报（加载即读标题，重复反而吵）。
    if (lastAnnouncedRoute !== null && lastAnnouncedRoute !== route) {
      var dom = (typeof window !== 'undefined') ? window.v2dom : null;
      if (dom && dom.announce) { dom.announce(t[0]); } else {
        var live = el('v2-live');
        if (live) { live.textContent = t[0]; }
      }
    }
    lastAnnouncedRoute = route;
    restoreFocusOnRoute(route);
    // 仅当 hash 缺失或首段非法时补默认值；保留 #/files/<subdir> 等子路径。
    var raw = String(window.location.hash || '').replace(/^#\/?/, '').split('?')[0];
    var first = raw.split('/')[0];
    if (!raw || ROUTES.indexOf(first) === -1) {
      try { history.replaceState(null, '', routeHref(route)); } catch (e) { /* file:// */ }
    }
  }

  /**
   * 装配工具层依赖（唯一装配点）。
   *
   * 工具之间不再直接互相 `window.v2xxx`（会形成网状依赖 + 隐式加载顺序契约），
   * 一律经 `v2util.dep('名字')` 取（见 docs/designs/webui-util-layer.md）。
   * 在**所有脚本求值之后、任一视图初始化之前**执行 —— 这正是 shell.js init 的位置。
   */
  function wireUtils() {
    // 按 `aria-modal="true"` 声明**自动**挂焦点陷阱（此前 7 个静态模态一个都没挂，
    // Tab 一按就逃到背景页面 —— WCAG 2.4.3）。
    if (window.v2focusTrap && window.v2focusTrap.auto) { window.v2focusTrap.auto(); }
    // 窄屏（≤760px）`cards-narrow` 表变卡片、`thead` 隐藏 ⇒ 列名靠 `td[data-label]`。按**表头**
    // 自动补，一处覆盖全部 19 张表（此前只有 3 张手写，其余手机上是一串裸值）。
    if (window.v2dom && window.v2dom.autoLabelTables) { window.v2dom.autoLabelTables(); }
    if (!window.v2util) { return; }
    window.v2util.configure({
      toast: window.v2toast,
      err: window.v2err,
      focusTrap: window.v2focusTrap,
      banner: window.v2banner,
      inflight: window.v2inflight
    });
  }

  function init() {
    wireUtils();
    var saved = null;
    try { saved = localStorage.getItem(THEME_KEY); } catch (e) { saved = null; }
    var prefersDark = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
    applyTheme(resolveTheme(saved, prefersDark));

    var toggle = el('v2-theme-toggle');
    if (toggle) {
      toggle.addEventListener('click', function () {
        var next = document.documentElement.getAttribute('data-theme') === 'dark' ? 'light' : 'dark';
        applyTheme(next);
      });
    }

    Array.prototype.forEach.call(document.querySelectorAll('[data-route]'), function (node) {
      var go = function () {
        window.location.hash = routeHref(node.getAttribute('data-route'));
        renderRoute(); // 立即渲染，避免 e2e/键盘操作等待 hashchange
      };
      node.addEventListener('click', go);
      // ★ `role="link"` 是**声明**，浏览器不会因此让 Enter 生效 —— 必须自己接键盘。
      // 实测（修前）：把 `.nav[data-route=transfer]` 聚焦后按 Enter，hash 仍是 `#/files`，
      // 键盘用户完全无法切换页面（WCAG 2.1.1 失败）。
      node.addEventListener('keydown', function (ev) {
        if (ev.key === 'Enter' || ev.key === ' ') {
          ev.preventDefault();
          go();
        }
      });
    });

    // 视图拿到真实数据后可覆盖副标题（带 route 校验，避免跨页残留）。
    document.addEventListener('v2:subtitle', function (ev) {
      var d = ev && ev.detail;
      var sub = el('v2-subtitle');
      if (!d || !sub) { return; }
      if (sub.dataset.route && d.route && sub.dataset.route !== d.route) { return; }
      if (d.text) {
        sub.textContent = d.text;
        // 标记「当前是视图写入的真实计数」：语言切换的静态重置**不得**把它覆盖成静态文案
        // （否则切一次语言，副标题上的真实计数就变回写死的说明，属假数据）。
        sub.dataset.dynamic = '1';
      }
    });

    window.addEventListener('hashchange', renderRoute);
    renderRoute();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
