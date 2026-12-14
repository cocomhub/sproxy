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

  /**
   * 空态闸门：管理「暂无数据」提示的显示/隐藏。
   *
   * 为什么需要（2026-11-30 实测）：多个视图在**请求失败**时执行 `render([])`，于是页面同时出现
   * 「通知读取失败」**和**「暂无通知记录」—— 两个互相矛盾的结论（失败 ≠ 没有记录）。
   * 用户看到「暂无记录」会以为清理干净了，实际是没读到。
   *
   * 语义（只有**成功加载且为 0 条**才显示空态）：
   *   gate.rows(n)     有 n 行 ⇒ 隐藏空态；n === 0 ⇒ 显示（成功装载但为空）
   *   gate.unknown()   结果未知（失败/被取代）⇒ **隐藏**空态，不假装知道
   *
   * @param {string} emptyId 空态元素 id
   * @param {{text?:string}} [opts] text：可选文案覆盖（如「此目录为空」/「没有匹配」）
   * @returns {{rows:function(number):void, unknown:function():void}}
   */
  function emptyGate(emptyId, opts) {
    var o = opts || {};
    return {
      rows: function (n) {
        var e = el(emptyId);
        if (!e) { return; }
        if (o.text) {
          var b = e.querySelector('b');
          if (b) { b.textContent = o.text; }
        }
        // subtext：副说明（`.muted`）。筛选无结果时「提交下载链接后在此查看」这类默认副文案
        // 同样是错的（用户明明已经提交过任务），需要一起换掉。
        if (o.subtext) {
          var sub = e.querySelector('.muted');
          if (sub) { sub.textContent = o.subtext; }
        }
        e.hidden = n > 0;
      },
      unknown: function () {
        var e = el(emptyId);
        if (e) { e.hidden = true; }
      }
    };
  }

  /**
   * showTableLoading 在表体里放一行「加载中…」（单一实现，2026-12-11）。
   *
   * 为什么需要：表格首帧是**纯空白**（tbody 空 + 空态 hidden），用户会以为「没有数据」；
   * 而有数据时若先渲染空态再渲染数据，又会闪一下「暂无…」。此前只有控制台「卷」表用了
   * 一份局部实现，其余 8 个列表各自空白。
   */
  function showTableLoading(tbody, cols) {
    var tb = typeof tbody === 'string' ? el(tbody) : tbody;
    if (!tb) { return; }
    tb.textContent = '';
    var tr = document.createElement('tr');
    // `data-loading`：占位行**不是数据行**。测试/门禁里「等到某行出现」必须排除它
    // （否则会把「加载中…」当成数据读走 —— 2026-12-11 实测 12 个 e2e 因此假失败）。
    tr.setAttribute('data-loading', '1');
    var td = document.createElement('td');
    td.colSpan = cols || 5;
    td.className = 'muted';
    td.textContent = '加载中…';
    tr.appendChild(td);
    tb.appendChild(tr);
  }

  /** clearTableBody 清空表体（失败时用：不留「加载中…」的假象）。 */
  function clearTableBody(tbody) {
    var tb = typeof tbody === 'string' ? el(tbody) : tbody;
    if (tb) { tb.textContent = ''; }
  }

  /**
   * loadingState 列表「开始加载」的统一入口：没有行时放「加载中…」，并**隐藏空态**。
   *
   * 关键取舍：**只在表体还没有行时**插入占位（轮询/手动刷新时保留旧数据 —— 每 5 秒把
   * 任务表清空再填是另一种糟糕体验），同时把「暂无 X」藏起来（否则「加载中」与
   * 「暂无」两个矛盾结论同时出现，实测 shares/audit/notify 都会闪「暂无…」）。
   */
  function loadingState(tbody, emptyId, cols) {
    var tb = typeof tbody === 'string' ? el(tbody) : tbody;
    if (tb && !tb.querySelector('tr')) { showTableLoading(tb, cols); }
    if (emptyId) {
      var e = el(emptyId);
      if (e) { e.hidden = true; }
    }
  }

  /** 表头纯文本（去掉排序标记 / 按钮 / 勾选框）。 */
  function headerLabelOf(th) {
    if (!th || !th.cloneNode) { return ''; }
    var clone = th.cloneNode(true);
    var junk = clone.querySelectorAll('.sort-mark, button, input, svg');
    Array.prototype.forEach.call(junk, function (n) { if (n && n.parentNode) { n.parentNode.removeChild(n); } });
    return String(clone.textContent || '').trim();
  }

  /**
   * focusRegion 把焦点放到一个**容器**上（列表重渲染后用）。
   *
   * 为什么需要（2026-12-07，人工使用体验）：行内动作（删除/重命名）完成后列表会整体重渲染，
   * 用户原本聚焦的那个按钮**被销毁** ⇒ 焦点落回 `<body>`，键盘用户必须从头 Tab 一遍；
   * 连续删除时尤其难受。重渲染后把焦点放到列表容器（`tabindex=-1`，可用 Tab 继续进入行内控件），
   * 读屏也会重新播报区域上下文。
   *
   * @param {HTMLElement|null} node
   */
  function focusRegion(node) {
    if (!node || typeof node.focus !== 'function') { return; }
    if (!node.hasAttribute || !node.hasAttribute('tabindex')) {
      if (node.setAttribute) { node.setAttribute('tabindex', '-1'); }
    }
    try { node.focus(); } catch (err) { /* 不可聚焦：忽略 */ }
  }

  // ── 「重渲染后焦点归位」的登记机制 ──
  //
  // 契约：行内动作（解决/撤销/删除/恢复）会让列表**整体重渲染**，原来聚焦的按钮被销毁 ⇒ 焦点落回 body。
  // 用法：动作处理函数里 `markRefocus('#v2-xx-body')`（在重新取数/渲染**之前**），
  // 视图的 render 函数末尾 `applyRefocus()`（此时 DOM 已是新的）。
  // 之所以做成"登记 + 应用"两步：渲染是异步到达的，动作里拿不到「渲染完成」这个时刻。
  var pendingRefocusSelector = '';

  /** markRefocus 登记「下次渲染完成后把焦点放到哪个容器」。 */
  function markRefocus(selector) {
    pendingRefocusSelector = String(selector || '');
  }

  /** applyRefocus 若已登记则聚焦该容器（不存在时静默跳过）。 */
  function applyRefocus() {
    var sel = pendingRefocusSelector;
    if (!sel) { return; }
    pendingRefocusSelector = '';
    var node = null;
    try { node = document.querySelector(sel); } catch (err) { node = null; }
    if (node) { focusRegion(node); }
  }

  /**
   * syncTableLabels 给 `table.cards-narrow` 的每一格按**表头**补 `data-label`。
   *
   * 为什么需要（2026-12-05）：窄屏（≤760px）这些表会变成卡片，`thead` 隐藏，列名完全靠
   * `td[data-label]::before`。19 张表里此前只有 3 张手写了 label ⇒ 其余在手机上是一串裸值
   * （「demo / local / rw / 512 MiB / 1 KiB」不知道哪个是容量）。
   *
   * 为什么从表头派生而不是逐视图手写：表头是**唯一事实源**（列改名自动同步），也不会有
   * 13 个视图各写一份、漏一处就静默退化。已显式设置 `data-label` 的格子（如 files-view 的
   * `cell(..., '修改')` 用简写）**不覆盖**；操作列（`.actions`，CSS 里跨整行）与空表头跳过。
   *
   * @param {HTMLTableElement} table
   */
  function syncTableLabels(table) {
    if (!table || !table.querySelectorAll) { return; }
    var ths = table.querySelectorAll('thead th');
    if (!ths || !ths.length) { return; }
    var labels = Array.prototype.map.call(ths, headerLabelOf);
    var rows = table.querySelectorAll('tbody tr');
    Array.prototype.forEach.call(rows, function (tr) {
      var tds = tr ? tr.children : null;
      if (!tds) { return; }
      for (var i = 0; i < tds.length && i < labels.length; i++) {
        var td = tds[i];
        if (!td || !td.setAttribute) { continue; }
        if (td.hasAttribute && td.hasAttribute('data-label')) { continue; }   // 显式优先
        if (td.classList && td.classList.contains('actions')) { continue; }    // 跨整行
        if (!labels[i]) { continue; }
        td.setAttribute('data-label', labels[i]);
      }
    });
  }

  /**
   * autoLabelTables 让**所有** `table.cards-narrow` 在内容变化后自动补列名。
   *
   * 用 MutationObserver（只观察 childList：我们只**读**结构并**写**属性，不会自激）。
   * 一处接线覆盖全部视图 —— 逐个渲染函数调用会再漏（13 张表）。
   *
   * @param {Document} [doc]
   * @returns {function()} 停止监听
   */
  function autoLabelTables(doc) {
    var d = doc || (typeof document !== 'undefined' ? document : null);
    if (!d || typeof MutationObserver === 'undefined') { return function () {}; }
    var tables = d.querySelectorAll('table.cards-narrow');
    Array.prototype.forEach.call(tables, syncTableLabels);
    var mo = new MutationObserver(function (recs) {
      var touched = [];
      recs.forEach(function (r) {
        var node = r.target;
        if (!node) { return; }
        var table = node.closest ? node.closest('table.cards-narrow') : null;
        if (table && touched.indexOf(table) === -1) { touched.push(table); }
      });
      touched.forEach(syncTableLabels);
    });
    mo.observe(d.body || d.documentElement, { childList: true, subtree: true });
    return function stop() { mo.disconnect(); };
  }

  /**
   * scrollListIntoView 把列表滚回可见区域顶部。
   *
   * 为什么需要（2026-12-05）：列表切到**另一页**（或换了筛选/排序）时内容整体替换，但滚动位置
   * 不变 —— 用户看到的还是"底部那几行"，以为按钮没生效。「加载更多」是**追加**，则不应滚动
   * （保留阅读位置），所以调用方要区分这两类操作。
   *
   * 用 `scrollIntoView({block:'start'})` 而不是直接改 `.content.scrollTop`：列表可能在任意
   * 滚动容器里（控制台分区 / 抽屉），由浏览器找最近的可滚动祖先最稳。
   *
   * @param {HTMLElement|null} node 列表容器或表格
   */
  function scrollListIntoView(node, block) {
    if (!node || !node.scrollIntoView) { return; }
    try {
      // `block`：翻页/筛选后用 'start'（把列表顶到视口顶部）；行导航用 'nearest'
      // （只在行不可见时最小滚动 —— 否则每按一次 j 都会把当前行拽到页面最上方）。
      node.scrollIntoView({ block: block || 'start' });
    } catch (err) {
      // 老浏览器/测试替身不支持 options 形式：退化为无参调用。
      node.scrollIntoView();
    }
  }

  /**
   * emptyFilterHint 按「当前是否有搜索/筛选」给出空态文案（纯函数，便于单测）。
   *
   * 为什么（2026-12-05）：列表的空态默认写「暂无 X / 提交链接后在此查看」—— 但**筛选后无结果**
   * 沿用同一句就是错的：用户明明有数据，只是不匹配。实测控制台任务搜索与回收站按卷筛选都会
   * 显示「暂无/为空」，让人以为数据没了。
   *
   * @param {string} label 名词（如「任务」「事项」「文件」）
   * @param {{query?:string, filtered?:boolean}} state query=搜索词；filtered=是否有其它筛选
   * @returns {{text:string, subtext:string}|null} 无筛选返回 null（调用方用默认文案）
   */
  function emptyFilterHint(label, state) {
    var st = state || {};
    var q = String(st.query || '').trim();
    if (!q && !st.filtered) { return null; }
    // 整句仍是**词典里的一条**，变量用**命名占位符**在翻译后回填 —— 这样既能写出精确文案
    // （`没有匹配「{{q}}」的任务`），也不会因为拼接片段漏翻（2026-12-06 用户裁定）。
    // 文案承诺了「清除搜索或筛选条件可查看全部」⇒ **必须给按钮**（2026-12-13 实测：
    // 三处空态都只有这句话、没有按钮，用户得自己挨个清控件）。
    var action = (typeof st.onClear === 'function') ? { label: '清除筛选', run: st.onClear } : null;
    if (q) {
      return {
        text: '没有匹配「{{q}}」的{{label}}',
        params: { q: q, label: label || '' },
        subtext: '清除搜索或筛选条件可查看全部。',
        action: action
      };
    }
    return {
      text: '没有匹配当前筛选的{{label}}',
      params: { label: label || '' },
      subtext: '清除搜索或筛选条件可查看全部。',
      action: action
    };
  }

  /**
   * applyEmptyHint 把 emptyFilterHint 的结果写进空态（主文案 + 副说明），并按需翻译。
   *
   * 翻译走 `v2i18n.tp(text, params)`：词典里存的是**带占位符的整句**，变量在翻译后回填。
   */
  function applyEmptyHint(emptyEl, hint) {
    if (!emptyEl || !hint) { return; }
    var i18n = (typeof window !== 'undefined') ? window.v2i18n : null;
    var tr = function (txt) { return (i18n && i18n.tp) ? i18n.tp(txt, hint.params) : txt; };
    var b = emptyEl.querySelector('b');
    if (b) { b.textContent = tr(hint.text); }
    var sub = emptyEl.querySelector('.muted');
    if (sub) { sub.textContent = tr(hint.subtext); }
    // 「清除筛选」按钮：每次重建（绑定新回调），无 action 时移除（避免残留上一次的筛选出路）。
    var old = emptyEl.querySelector('[data-empty-clear]');
    if (old) { old.parentNode.removeChild(old); }
    if (hint.action && hint.action.run) {
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn btn-sm';
      btn.setAttribute('data-empty-clear', '1');
      btn.textContent = tr(hint.action.label);
      btn.addEventListener('click', function () { hint.action.run(); });
      if (sub && sub.parentNode) { sub.parentNode.insertBefore(btn, sub.nextSibling); }
      else { emptyEl.appendChild(btn); }
    }
  }

  /**
   * onRouteAway 注册「hash 路由变化」回调（**唯一实现**）。
   *
   * 为什么需要（2026-12-13 浏览器实测）：抽屉/设置面板/命令面板都是**单例浮层**，
   * 打开后切到别的路由会**留在新页面上**（遮罩盖住内容、焦点被拖进浮层）。
   * 之前每处各自 `addEventListener('hashchange', …)`，判定「是不是同一路由」的写法还不一致。
   * 这里只做一件事：hash 真的变了才回调（交给调用方决定关不关 —— 例如抽屉在 `#/files` 内保留）。
   *
   * @param {(hash: string) => void} fn
   */
  function onRouteAway(fn) {
    if (typeof window === 'undefined' || typeof fn !== 'function') { return; }
    var last = String((typeof location !== 'undefined' && location.hash) || '');
    window.addEventListener('hashchange', function () {
      var now = String((typeof location !== 'undefined' && location.hash) || '');
      if (now === last) { return; }
      last = now;
      fn(now);
    });
  }

  /**
   * announce 向读屏播报一条状态（写入壳层的 `#v2-live`，`role=status aria-live=polite`）。
   *
   * 为什么收敛到这里（2026-12-10）：`console.js` / `keyboard.js` / `preview.js` / `shell.js`
   * 各写了一份「取 #v2-live 再赋 textContent」——同一语义 5 份实现，任一处想加「播报去抖 /
   * 清空 / 语言切换重播」都得改 5 遍，且容易漏（新视图会再抄一份）。
   */
  /**
   * rowFocusKey 取表格里**当前键盘行**的键（重建后据此恢复）。
   *
   * 为什么需要（2026-12-11 真实浏览器实测）：传输页每 5 秒轮询重渲染任务表，行是**整体重建**的
   * ⇒ 键盘用户刚用 `j/k`（或方向键）定位到第 7 行，5 秒后 `.row-focus` 消失、焦点掉回 `<body>`，
   * 再按 `j` 又从第 1 行开始。这不是「样式丢了」，而是**位置被定时器周期性抹掉**。
   *
   * 只在「焦点确实落在表内」时返回键：否则后台刷新会抢走搜索框/其它控件的焦点。
   *
   * @param {Element} tbody 表体
   * @param {string} attr 行键属性名（如 'data-task-id'）
   * @returns {string|null}
   */
  function rowFocusKey(tbody, attr) {
    if (!tbody) { return null; }
    var ae = document.activeElement;
    if (ae && ae !== document.body && tbody.contains(ae)) {
      var r = (ae.closest && ae.closest('[' + attr + ']')) || ae;
      return r.getAttribute ? r.getAttribute(attr) : null;
    }
    var marked = tbody.querySelector('tr.row-focus[' + attr + ']');
    return marked ? marked.getAttribute(attr) : null;
  }

  /**
   * elemSignature 返回元素在「行重建后仍能找回」的签名（tag|id|data-action|class + 同签名序号）。
   *
   * 为什么不只记行键：轮询重渲染后 `setRowFocus` 把焦点放到**整行**，而用户原本可能聚焦在行内
   * 某个按钮（如「详情」）上 —— 焦点从按钮跳到行是**语义降级**：再按 Enter 触发的是行主操作，
   * 不是他刚才那个按钮（2026-12-13 实测：5 秒后 activeElement 由 BUTTON 变成 TR）。
   */
  function elemSignature(row, el) {
    if (!row || !el || el === row) { return null; }
    var sigOf = function (n) {
      return n.tagName + '|' + (n.id || '') + '|' +
        ((n.getAttribute && n.getAttribute('data-action')) || '') + '|' +
        (typeof n.className === 'string' ? n.className : '');
    };
    var want = sigOf(el);
    var peers = Array.prototype.filter.call(row.querySelectorAll('*'), function (n) { return sigOf(n) === want; });
    var idx = peers.indexOf(el);
    if (idx < 0) { return null; }
    return { sig: want, idx: idx };
  }

  /**
   * captureRowFocus 记录「当前焦点在表内的哪一行、哪一控件」（供重渲染后原样恢复）。
   *
   * @returns {{key: string, focus: ({sig: string, idx: number}|null)}|null}
   */
  function captureRowFocus(tbody, attr) {
    if (!tbody) { return null; }
    var ae = document.activeElement;
    if (!ae || ae === document.body || !tbody.contains(ae)) {
      // 没有真实焦点时沿用 `.row-focus` 标记（j/k 导航后的状态）。
      var key = rowFocusKey(tbody, attr);
      return key ? { key: key, focus: null } : null;
    }
    var row = (ae.closest && ae.closest('[' + attr + ']')) || null;
    if (!row) { return null; }
    return { key: row.getAttribute(attr), focus: elemSignature(row, ae) };
  }

  /**
   * restoreRowFocus 按 captureRowFocus 的结果恢复焦点：**优先回到行内同一控件**，
   * 找不到才退回「恢复整行」（保持既有行为，不抢焦点到别的行）。
   *
   * @returns {boolean} 是否恢复了焦点
   */
  function restoreRowFocus(tbody, attr, cap) {
    if (!tbody || !cap || !cap.key) { return false; }
    var rows = tbody.querySelectorAll('tr[' + attr + ']');
    var row = null;
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].getAttribute(attr) === cap.key) { row = rows[i]; break; }
    }
    if (!row) { return false; }   // 该行已不在当前页（被过滤/删除）：不抢焦点
    if (cap.focus) {
      var peers = Array.prototype.filter.call(row.querySelectorAll('*'), function (n) {
        return (n.tagName + '|' + (n.id || '') + '|' +
          ((n.getAttribute && n.getAttribute('data-action')) || '') + '|' +
          (typeof n.className === 'string' ? n.className : '')) === cap.focus.sig;
      });
      var target = peers[cap.focus.idx];
      if (target && target.focus) {
        try { target.focus({ preventScroll: true }); } catch (e) { target.focus(); }
        return true;
      }
    }
    return setRowFocus(tbody, attr, cap.key);
  }

  /** setRowFocus 按行键恢复键盘行（.row-focus + tabindex=-1 + 焦点；不滚动页面）。 */
  function setRowFocus(tbody, attr, key) {
    if (!tbody || !key) { return false; }
    var rows = tbody.querySelectorAll('tr[' + attr + ']');
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].getAttribute(attr) !== key) { continue; }
      rows[i].classList.add('row-focus');
      rows[i].setAttribute('tabindex', '-1');
      try { rows[i].focus({ preventScroll: true }); } catch (e) { rows[i].focus(); }
      return true;
    }
    return false;   // 该行已不在当前页（被过滤/删除）：不抢焦点，交给用户继续操作
  }

  /**
   * inflightGuard 写操作在途保护（唯一实现 `v2/inflight.js`）。
   *
   * 为什么放在 dom：9 个视图都写过同一行「有 v2inflight 就用 guard，否则直接执行 fn」——
   * 容错策略只该有一处，否则「未装配时是否仍执行」会各自漂移。
   */
  function inflightGuard(btn, fn, opts) {
    // 经工具层依赖取（L0b：工具之间不得直连其它工具全局；与 `bannerOf` 同一款）。
    var U = (typeof window !== 'undefined') ? window.v2util : null;
    var I = (U && U.dep) ? U.dep('inflight') : null;
    if (I && I.guard) { return I.guard(btn, fn, opts); }
    return fn();
  }

  /**
   * tp 整句模板 + 命名占位符（**唯一实现**）。
   *
   * 为什么收敛（2026-12-13）：`config-console.tp` / `trash.tpText` / `cache-pools.cacheTp`
   * 三处各写了一份「有 v2i18n 就用 tp，否则手工 replace」——同一语义三种名字，
   * 新增视图必然再抄一份。统一走这里；`v2i18n` 缺失时（node 单测 / 极端脚本顺序）
   * 退回纯替换，保证 `{{name}}` 不会被漏成字面量。
   */
  function tp(tpl, params) {
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    if (I && I.tp) { return I.tp(tpl, params); }
    var out = String(tpl == null ? '' : tpl);
    Object.keys(params || {}).forEach(function (k) {
      out = out.split('{{' + k + '}}').join(String(params[k]));
    });
    return out;
  }

  function announce(text) {
    var live = el('v2-live');
    if (live) { live.textContent = String(text == null ? '' : text); }
  }

  return { announce: announce, el: el, sel: sel, all: all, enc: enc, pct: pct, bannerOf: bannerOf, emptyGate: emptyGate, tp: tp, inflightGuard: inflightGuard,
    rowFocusKey: rowFocusKey, setRowFocus: setRowFocus,
    captureRowFocus: captureRowFocus, restoreRowFocus: restoreRowFocus,
    showTableLoading: showTableLoading, clearTableBody: clearTableBody, loadingState: loadingState,
    emptyFilterHint: emptyFilterHint, applyEmptyHint: applyEmptyHint, focusRegion: focusRegion,
    onRouteAway: onRouteAway, markRefocus: markRefocus, applyRefocus: applyRefocus,
    scrollListIntoView: scrollListIntoView,
    syncTableLabels: syncTableLabels, autoLabelTables: autoLabelTables };
});
