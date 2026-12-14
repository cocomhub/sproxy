// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 键盘与 a11y：命令面板（⌘K / Ctrl+K）、g 前缀跳转、列表 j/k/x/Enter、
// 快捷键帮助（?）、密度切换、aria-live 播报。纯匹配逻辑可在 Node 下 require 单测。
'use strict';

(function () {
  var THEME_KEY = 'sproxy_v2_theme';
  var DENSITY_KEY = 'sproxy_v2_density';

  /**
   * sectionCommandItems 从**两条左栏 DOM** 生成「分区」命令项。
   *
   * 为什么不再手写清单（2026-12-10 真实浏览器实测）：手写表长期漂移 ——
   *   - 全部标成「控制台 · X」，但 volumes/cache/mesh/hub/verify/audit/access/config/notify
   *     已在「系统」域（用户搜「巡检」看到「控制台 · 巡检」，跳过去却是「系统 / 巡检」）；
   *   - 还留着已迁走的 `云端任务`（现在在传输页），且缺了十几个分区。
   * 名字只从渲染好的左栏取（跟随语言），域名只从顶部导航取 —— 单一来源，新增分区自动纳入。
   */
  function sectionCommandItems() {
    var out = [];
    // Node（单测）无 DOM ⇒ 返回空表；分区项只在浏览器里生成。
    if (typeof document === 'undefined') { return out; }
    [['v2-cs-nav', 'console'], ['v2-sys-nav', 'system']].forEach(function (pair) {
      var navId = pair[0];
      var domain = pair[1];
      var nav = document.getElementById(navId);
      if (!nav) { return; }
      var domainLabel = labelOf('.nav[data-route="' + domain + '"]', domain);
      Array.prototype.forEach.call(nav.querySelectorAll('[data-cs]'), function (b) {
        var cs = b.getAttribute('data-cs');
        var lab = b.querySelector('.rail-txt') || b;
        var txt = (lab.textContent || '').replace(/\s+/g, ' ').trim() || cs;
        out.push({
          id: 'cs-' + cs,
          label: domainLabel + ' · ' + txt,
          kind: 'section',
          route: domain,
          cs: cs,
          keys: cs + ' ' + txt + ' ' + domainLabel
        });
      });
    });
    return out;
  }

  function commandItems() {
    return [
      { id: 'nav-files', label: '前往 文件', kind: 'nav', route: 'files', keys: 'files 文件' },
      { id: 'nav-transfer', label: '前往 传输', kind: 'nav', route: 'transfer', keys: 'transfer 传输' },
      { id: 'nav-trash', label: '前往 回收站', kind: 'nav', route: 'trash', keys: 'trash 回收站' },
      { id: 'nav-console', label: '前往 控制台', kind: 'nav', route: 'console', keys: 'console 控制台' },
      { id: 'nav-system', label: '前往 系统', kind: 'nav', route: 'system', keys: 'system 系统' }
    ].concat(sectionCommandItems()).concat([
      { id: 'act-theme', label: '切换主题（亮/暗）', kind: 'action', act: 'theme', keys: 'theme 主题 亮色 暗色' },
      { id: 'act-density', label: '切换表格密度', kind: 'action', act: 'density', keys: 'density 密度 紧凑' },
      { id: 'act-help', label: '快捷键帮助', kind: 'action', act: 'help', keys: 'help 帮助 快捷键' },
      { id: 'act-legacy', label: '打开旧版界面', kind: 'action', act: 'legacy', keys: 'legacy 旧版' }
    ]);
  }

  function filterCommands(items, query) {
    var q = String(query == null ? '' : query).trim().toLowerCase();
    if (!q) { return (items || []).slice(); }
    return (items || []).filter(function (it) {
      return (it.label + ' ' + (it.keys || '')).toLowerCase().indexOf(q) !== -1;
    });
  }

  function clampIndex(index, len) {
    if (!len) { return 0; }
    return Math.max(0, Math.min(len - 1, index));
  }

  function nextIndex(current, len, delta) {
    if (!len) { return 0; }
    return ((current + delta) % len + len) % len;
  }

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {
      commandItems: commandItems, filterCommands: filterCommands,
      nextIndex: nextIndex, clampIndex: clampIndex
    };
  }

  if (typeof document === 'undefined') { return; }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  /**
   * isTyping 判断「用户正在**输入文本**」，用于决定是否让出快捷键。
   *
   * 为什么改成按 type 细分（2026-12-07，人工使用体验）：此前任何 `<input>` 都算 typing ⇒
   * 焦点落在**行内复选框**（`input.cb`）上时，`j / k / x` 全部失效 —— 键盘用户 Tab 到某行的勾选框后，
   * 行导航突然"死掉"，只能再 Tab 出去才能继续（很困惑）。
   * 复选框/单选框/按钮类控件不消费字符键，不应让出快捷键；文本类控件仍然让出（否则会打断输入）。
   *
   * @param {Element} t
   * @returns {boolean}
   */
  function isTyping(t) {
    if (!t) { return false; }
    var tag = (t.tagName || '').toLowerCase();
    if (tag === 'textarea' || tag === 'select' || t.isContentEditable) { return true; }
    if (tag !== 'input') { return false; }
    var type = ((t.getAttribute && t.getAttribute('type')) || 'text').toLowerCase();
    // 非文本录入的 input 类型：不消费字符键 ⇒ 不让出快捷键（Enter 由下方单独判断，交给原生行为）。
    var nonText = ['checkbox', 'radio', 'button', 'submit', 'reset', 'file', 'range', 'color'];
    return nonText.indexOf(type) < 0;
  }

  /** isFormControl 判断焦点是否在原生表单控件上（它的 Enter 有自己的语义，不能抢）。 */
  function isFormControl(t) {
    if (!t) { return false; }
    var tag = (t.tagName || '').toLowerCase();
    if (tag === 'button' || tag === 'a') { return true; }
    if (tag !== 'input' && tag !== 'select' && tag !== 'textarea') { return false; }
    return true;
  }

  /** 播报唯一实现在 `v2dom.announce`（此处只做别名）。 */
  function announce(text) {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.announce) { d.announce(text); return; }
    var live = el('v2-live');
    if (live) { live.textContent = text; }
  }

  function applyDensity(d) {
    var v = d === 'compact' ? 'compact' : 'cozy';
    document.documentElement.setAttribute('data-density', v);
    try { localStorage.setItem(DENSITY_KEY, v); } catch (e) { /* 忽略 */ }
    var btn = el('v2-density-toggle');
    if (btn) { btn.setAttribute('aria-pressed', v === 'compact' ? 'true' : 'false'); }
  }

  function toggleDensity() {
    var cur = document.documentElement.getAttribute('data-density') === 'compact' ? 'cozy' : 'compact';
    applyDensity(cur);
    if (window.v2i18n && window.v2i18n.applyAttrs) { window.v2i18n.applyAttrs(); }
    announce('表格密度：' + (cur === 'compact' ? '紧凑' : '舒适'));
  }

  function toggleTheme() {
    var next = document.documentElement.getAttribute('data-theme') === 'dark' ? 'light' : 'dark';
    document.documentElement.setAttribute('data-theme', next);
    try { localStorage.setItem(THEME_KEY, next); } catch (e) { /* 忽略 */ }
    if (window.v2i18n && window.v2i18n.applyAttrs) { window.v2i18n.applyAttrs(); }
    announce('主题：' + (next === 'dark' ? '暗色' : '亮色'));
  }

  var palette = { open: false, items: [], index: 0, restore: null };

  function renderPalette() {
    var list = el('v2-cmdk-list');
    if (!list) { return; }
    var input = el('v2-cmdk-input');
    list.textContent = '';
    if (!palette.items.length) {
      var none = document.createElement('div');
      none.className = 'cmdk-empty';
      // 空结果也要播报（读屏用户按键后若无反馈，会以为面板卡住）。
      none.setAttribute('role', 'status');
      none.textContent = '没有匹配的命令';
      list.appendChild(none);
      if (input && input.removeAttribute) { input.removeAttribute('aria-activedescendant'); }
      return;
    }
    palette.items.forEach(function (it, i) {
      var row = document.createElement('button');
      row.type = 'button';
      row.className = 'cmdk-item' + (i === palette.index ? ' active' : '');
      row.setAttribute('role', 'option');
      // combobox 模式：焦点始终在输入框，选项**不进 Tab 序列**（靠 ↑↓ + aria-activedescendant）。
      // 此前 21 条命令 = 21 次 Tab 才能走出去（实测 2026-12-12）。
      row.tabIndex = -1;
      // 每行必须有稳定 id，`aria-activedescendant` 才能指向它（combobox 标准模式）。
      row.id = 'v2-cmdk-opt-' + i;
      row.setAttribute('aria-selected', i === palette.index ? 'true' : 'false');
      row.textContent = it.label;
      row.addEventListener('mousedown', function (ev) { ev.preventDefault(); palette.index = i; runCommand(); });
      list.appendChild(row);
    });
    var active = list.children[palette.index];
    // 焦点始终在输入框（combobox 模式）⇒ 必须用 aria-activedescendant 告诉读屏「当前高亮的是哪一项」，
    // 否则按 ↑↓ 时读屏没有任何反馈（aria-selected 只是状态，不会被主动朗读）。
    if (input && active && active.id) {
      input.setAttribute('aria-activedescendant', active.id);
    } else if (input && input.removeAttribute) {
      input.removeAttribute('aria-activedescendant');
    }
    if (active && active.scrollIntoView) { active.scrollIntoView({ block: 'nearest' }); }
  }

  function openPalette() {
    if (palette.open) { closePalette(); return; }
    var box = el('v2-cmdk');
    var back = el('v2-cmdk-back');
    if (!box || !back) { return; }
    palette.open = true;
    palette.restore = document.activeElement;
    palette.items = filterCommands(commandItems(), '');
    palette.index = 0;
    back.hidden = false;
    box.hidden = false;
    var input = el('v2-cmdk-input');
    if (input) { input.value = ''; input.focus(); }
    renderPalette();
  }

  function closePalette() {
    var box = el('v2-cmdk');
    var back = el('v2-cmdk-back');
    if (box) { box.hidden = true; }
    if (back) { back.hidden = true; }
    palette.open = false;
    // 焦点兜底：`restore` 可能是 `<body>`（用 Ctrl+K 打开时没有触发元素）、已卸载或不可见 ——
    // 直接 focus 会静默失败，用户按 Esc 后焦点掉到 body、Tab 又要从页首走一遍（2026-12-13 实测）。
    var target = palette.restore;
    var usable = target && target.focus && target !== document.body && target.isConnected !== false &&
      (!target.getClientRects || target.getClientRects().length > 0);
    if (!usable) { target = el('v2-cmdk-open'); }
    if (target && target.focus) { target.focus(); }
    palette.restore = null;
  }

  /**
   * labelOf 取「用户看得见的名字」，用于播报（2026-12-10）。
   *
   * 旧实现播报内部标识符：`已切换到 system`、`控制台分区：shares` —— 读屏用户听到的是
   * 代码里的键名，既听不懂也搜不到（界面上的文字是「系统」「分享链接」）。
   * 名字**只从 DOM 取**（i18n 已按当前语言渲染好），不在此处再维护一份映射表。
   */
  function labelOf(sel, fallback) {
    if (typeof document === 'undefined') { return fallback; }
    var n = document.querySelector(sel);
    if (!n) { return fallback; }
    // 顶部导航项里可能带**计数徽标**（如「文件 6」）⇒ 只取标签 span 的文本，
    // 否则播报会读成「Switched to Files6」（实测 2026-12-10）。
    // 左栏静态项里图标是 `span.rail-ico`（aria-hidden）⇒ 优先 `.rail-txt`，其次标签 span。
    var lab = n.querySelector('.rail-txt') || n.querySelector('[data-i18n]') || n;
    var s = (lab.textContent || '').replace(/\s+/g, ' ').trim();
    return s || fallback;
  }

  function say(text, params) {
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    announce((I && I.tp) ? I.tp(text, params) : text);
  }

  function goRoute(route) {
    window.location.hash = '#/' + route;
    // 侧栏与窄屏导航都可能存在同名 [data-route]；只点**可见**的那个
    // （对隐藏元素 click 在部分浏览器不派发，且语义上拿不准点到了谁）。
    var nodes = document.querySelectorAll('[data-route="' + route + '"]');
    for (var i = 0; i < nodes.length; i += 1) {
      if (nodes[i].getClientRects().length > 0) { nodes[i].click(); break; }
    }
    say('已切换到 {{name}}', { name: labelOf('.nav[data-route="' + route + '"]', route) });
  }

  function selectConsoleSection(name) {
    var nav = document.querySelector('[data-cs="' + name + '"]');
    if (nav) { nav.click(); }
    say('已切换到 {{name}}', { name: labelOf('.rail [data-cs="' + name + '"]', name) });
  }

  function runCommand() {
    var it = palette.items[palette.index];
    if (!it) { return; }
    if (it.kind === 'nav') { goRoute(it.route); }
    else if (it.kind === 'section') {
      // 分区可能属于控制台或系统（域由左栏归属决定）⇒ 先切到它自己的域再选中分区。
      goRoute(it.route);
      setTimeout(function () { selectConsoleSection(it.cs); }, 0);
    } else if (it.act === 'theme') { toggleTheme(); }
    else if (it.act === 'density') { toggleDensity(); }
    else if (it.act === 'help') { toggleHelp(true); }
    else if (it.act === 'legacy') { window.location.href = '../index.html'; }
    closePalette();
  }

  /**
   * SHORTCUTS 是快捷键帮助的**唯一来源**（2026-12-07）。
   *
   * 为什么（人工使用体验 / 可发现性）：帮助面板的行此前是 HTML 里手写的**静态文本**，
   * 与 `onKeyDown` 的实现长期漂移 —— `Alt+1..9`（分区直跳）、`Alt+←/→`（切换分区）、
   * `/`（聚焦搜索）、`Ctrl/Cmd+A`（全选）、`Delete`（删除所选）**都已实现**，但帮助里一条都没有，
   * 用户只能靠猜或读代码才能发现。
   *
   * 维护纪律：**新增快捷键必须同时加到本表**（单测 `help_shortcuts.test.js` 会核对关键项）。
   */
  var SHORTCUTS = [
    { keys: '⌘K / Ctrl+K', desc: '命令面板' },
    { keys: 'Alt+1 … 9', desc: '直接跳转到第 N 个分区' },
    { keys: 'Alt+← / →', desc: '切换到上一个 / 下一个分区' },
    { keys: 'g f / t / r / c / s', desc: '跳到 文件 / 传输 / 回收站 / 控制台 / 系统' },
    { keys: '/', desc: '聚焦当前页的搜索/筛选框（文件 / 传输）' },
    { keys: 'j / k / ↑ / ↓', desc: '列表下一行 / 上一行' },
    { keys: 'Home / End', desc: '跳到列表首行 / 末行' },
    { keys: 'x', desc: '选中/取消选中当前行（文件 / 任务）' },
    { keys: 'Enter', desc: '当前行的主操作（进入目录 / 预览 / 任务详情 / 复制诊断 / 恢复）' },
    { keys: '⌘A / Ctrl+A', desc: '全选当前页（文件 / 任务）' },
    { keys: 'Delete', desc: '删除所选文件（需确认；仅文件页）' },
    { keys: '← / → / Home / End', desc: '文件详情抽屉的页签切换（页签聚焦时）' },
    { keys: '?', desc: '本帮助' },
    { keys: 'Esc', desc: '关闭面板/帮助/预览' }
  ];

  /** renderHelp 把 SHORTCUTS 渲染进帮助面板（幂等；每次打开都重渲染以跟随语言切换）。 */
  function renderHelp() {
    var body = el('v2-help-body');
    if (!body) { return; }
    body.textContent = '';
    SHORTCUTS.forEach(function (it) {
      var row = document.createElement('div');
      row.className = 'kv';
      var k = document.createElement('span');
      k.textContent = it.keys;
      var d = document.createElement('span');
      // 描述走 i18n（英文界面下按键说明也要翻译）。
      d.textContent = (window.v2i18n && window.v2i18n.t) ? window.v2i18n.t(it.desc) : it.desc;
      row.appendChild(k); row.appendChild(d);
      body.appendChild(row);
    });
  }

  function toggleHelp(force) {
    var box = el('v2-help');
    if (!box) { return; }
    var show = force === undefined ? box.hidden : force;
    var ft = (typeof window !== 'undefined' && window.v2focusTrap) ? window.v2focusTrap : null;
    if (show && !box.hidden) { return; }   // 已打开：幂等（避免重置焦点/记录错触发者）
    if (show) {
      // 触发者是**快捷键/命令面板**（不是固定按钮）⇒ 先记录当前焦点，关闭后归还给它。
      if (ft && ft.markRestore) { ft.markRestore(box); }
    }
    box.hidden = !show;
    if (show) {
      renderHelp();
      var close = box.querySelector('[data-close-help]');
      if (close) { close.focus(); }
      announce('快捷键帮助已打开');
    } else if (ft && ft.clearRestore) {
      ft.clearRestore(box);
    }
  }

  /**
   * listSpec 返回当前路由的「列表能力」：行集合 + 全选/批量删除的**目标控件 id**。
   *
   * 为什么必须按路由分能力（2026-12-12 浏览器实测，两条真缺陷）：
   *  - 进入回收站按 **Ctrl+A** ⇒ 勾中的是**隐藏的文件表全选**、还播报「已全选」（回收站只有 1 行）；
   *  - 进入回收站按 **Delete** ⇒ 弹出「删除所选？」——删的却是文件页里选中的文件
   *    （用户在回收站页的直觉是「删回收站里的这一项」）。
   * 根因是旧代码只判断「是不是列表」，目标恒指文件表。现在**目标由当前路由声明**，
   * 没有该能力的页直接不做（Ctrl+A 交还浏览器默认、Delete 不拦）。
   *
   * @returns {{rows: string, selectAll: (string|null), batchDelete: (string|null), scope: string}}
   */
  function listSpec() {
    var h = (typeof window !== 'undefined' && window.location.hash) ? window.location.hash : '';
    // 任务表已迁到「传输」页（2026-12-09 片 4）；它有全选但**没有**批量删除语义。
    if (h.indexOf('#/transfer') === 0) {
      return { rows: '#v2-cs-tasks tr[data-task-id]', selectAll: 'v2-cs-tasks-all', batchDelete: null, scope: 'tasks' };
    }
    // 事项表（2026-12-11）：25 行 × 2 个按钮 = 50 次 Tab 才能摸到某一行 ⇒ 与文件/任务同一套行导航。
    if (h.indexOf('#/console/issues') === 0) {
      return { rows: '#v2-cs-issues tr[data-issue-id]', selectAll: null, batchDelete: null, scope: 'issues' };
    }
    // 回收站（2026-12-11）：此前 `#/trash` 落到文件表分支，而文件表在这一页是隐藏的 ⇒ `j` 静默无效。
    if (h.indexOf('#/trash') === 0) {
      return { rows: '#v2-trash-body tr[data-name]', selectAll: null, batchDelete: null, scope: 'trash' };
    }
    // 其它控制台分区没有行光标语义。
    if (h.indexOf('#/console') === 0) { return { rows: '', selectAll: null, batchDelete: null, scope: 'none' }; }
    return { rows: '#v2-file-body tr[data-name]', selectAll: 'v2-select-all', batchDelete: 'v2-batch-delete', scope: 'files' };
  }

  /**
   * activeRows 返回**当前页面**可键盘导航的行（行集合与能力判定共用 listSpec，不再两处各写一份）。
   *
   * @returns {NodeListOf<HTMLTableRowElement>|Array}
   */
  function activeRows() {
    var spec = listSpec();
    return spec.rows ? document.querySelectorAll(spec.rows) : [];
  }

  /** rowLabel 取行的可读名（任务用文件名/ID，文件用文件名）。 */
  function rowLabel(r) {
    // `data-row-label` 给「名字不直观」的表（事项表：类型中文名 + 路径）用，避免念一串 uuid。
    return r.getAttribute('data-row-label') || r.getAttribute('data-name') ||
      r.getAttribute('data-task-id') || r.getAttribute('data-issue-id') || '';
  }

  function moveRow(delta) {
    var rows = activeRows();
    if (!rows.length) { return; }
    // 起点优先取**焦点实际所在行**（2026-12-07）：此前只看 `.row-focus` 标记，
    // 用户 Tab 到第 5 行的按钮后再按 j，会从上一次 j/k 停留的位置继续 —— 与自己所在位置脱节。
    var cur = -1;
    var ae = document.activeElement;
    if (ae && ae.closest) {
      for (var ai = 0; ai < rows.length; ai++) {
        if (rows[ai] === ae || rows[ai].contains(ae)) { cur = ai; break; }
      }
    }
    if (cur < 0) {
      for (var i = 0; i < rows.length; i++) {
        if (rows[i].classList.contains('row-focus')) { cur = i; break; }
      }
    }
    var next = cur < 0 ? (delta > 0 ? 0 : rows.length - 1) : (cur + delta);
    focusRowAt(clampIndex(next, rows.length));
  }

  /** focusRowAt 把键盘行移到第 idx 行（唯一实现：j/k、↑/↓、Home/End 都走这里）。 */
  function focusRowAt(idx) {
    var rows = activeRows();
    if (!rows.length) { return; }
    var next = clampIndex(idx, rows.length);
    rows.forEach(function (r) { r.classList.remove('row-focus'); r.removeAttribute('tabindex'); });
    rows[next].classList.add('row-focus');
    rows[next].setAttribute('tabindex', '-1');
    try { rows[next].focus({ preventScroll: true }); } catch (e) { rows[next].focus(); }
    // 行可能在视口外（长列表）：用 'nearest' 最小滚动（只在不可见时动，且不把行拽到顶部）。
    var dom = (typeof window !== 'undefined') ? window.v2dom : null;
    if (dom && dom.scrollListIntoView) { dom.scrollListIntoView(rows[next], 'nearest'); }
    announce('第 ' + (next + 1) + ' 行：' + rowLabel(rows[next]));
  }


  function focusedRow() {
    var rows = activeRows();
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].classList.contains('row-focus')) { return rows[i]; }
    }
    return null;
  }

  function toggleRowSelection() {
    var row = focusedRow();
    if (!row) { return; }
    var cb = row.querySelector('.cb');
    if (!cb) {
      // 回收站/事项表**没有选择语义**：此前按 x 毫无反应（实测 2026-12-12），
      // 用户只会以为界面卡住 —— 明确说清「这页不支持」。
      say('当前列表不支持选择');
      return;
    }
    cb.checked = !cb.checked;
    cb.dispatchEvent(new Event('change', { bubbles: true }));
    announce((cb.checked ? '已选择 ' : '已取消选择 ') + rowLabel(row));
  }

  function openRow() {
    var row = focusedRow();
    if (!row) { return; }
    // 控制台任务页：Enter = 打开该任务详情（与文件页「Enter 打开当前行」同一语义）。
    var detail = row.querySelector('[data-task-detail]');
    if (detail) { detail.click(); return; }
    // 事项表：Enter = 复制诊断（该表唯一**无副作用**的主操作；解决/忽略是写操作，必须显式点）。
    var diag = row.querySelector('[data-issue-action="copy-diagnostic"]');
    if (diag) { diag.click(); return; }
    // 回收站：Enter = 恢复（该页主操作，且**可逆**；彻底删除是破坏性动作，必须显式点按钮）。
    var restore = row.querySelector('[data-trash-restore]');
    if (restore) { restore.click(); return; }
    var link = row.querySelector('a[data-preview], td a');
    if (link) { link.click(); }
  }

  var pendingG = 0;

  /**
   * sectionOrder 返回控制台分区的**真实顺序**（从导航 DOM 读，`data-cs` 属性）。
   *
   * 为什么不再写死数组（2026-12-07，人工使用体验 / 键盘）：此前这里有一份**手写的 8 项**
   * `CS_ORDER`，而 `console.js` 里是**13 项**（多了 volumes / cache / mesh / hub / shares）——
   * 两份清单长期漂移，导致 `Alt+←/→` **永远走不到那 5 个分区**（键盘用户根本到不了缓存池/Mesh/Hub 等）。
   * 以 DOM 为准 ⇒ 新增分区自动纳入，不会再漂移。
   *
   * @returns {string[]}
   */
  function sectionOrder() {
    var out = [];
    // 两域各一条左栏（控制台 / 系统）：按当前路由选栏，避免 Alt 键跨域乱跳。
    var h = (typeof window !== 'undefined' && window.location.hash) ? window.location.hash : '';
    var nodes = document.querySelectorAll(h.indexOf('#/system') === 0 ? '#v2-sys-nav [data-cs]' : '#v2-cs-nav [data-cs]');
    Array.prototype.forEach.call(nodes, function (n) {
      var v = n.getAttribute('data-cs');
      if (v && out.indexOf(v) < 0) { out.push(v); }
    });
    return out;
  }

  /** domainOfSection 由左栏 DOM 判断某分区属于哪个域（单一来源，别再手写映射）。 */
  function domainOfSection(name) {
    var sys = document.querySelector('#v2-sys-nav [data-cs="' + name + '"]');
    return sys ? 'system' : 'console';
  }

  function selectSectionByIndex(idx) {
    var order = sectionOrder();
    var name = order[idx];
    if (!name) { return; }
    var domain = domainOfSection(name);
    // 跨域时先切顶层路由（shell 负责切 panel），再点左栏项。
    if ((window.location.hash || '').indexOf('#/' + domain) !== 0) { goRoute(domain); }
    setTimeout(function () { selectConsoleSection(name); }, 0);
  }

  function cycleSection(delta) {
    var order = sectionOrder();
    var cur = 0;
    var active = document.querySelector('[data-cs][aria-current="page"]');
    if (active) {
      var i = order.indexOf(active.getAttribute('data-cs'));
      if (i >= 0) { cur = i; }
    }
    selectSectionByIndex(nextIndex(cur, order.length, delta));
  }

  /**
   * focusSearch 聚焦「当前页的搜索/筛选框」。
   *
   * 此前 `/` 一律跳到文件页搜索框 —— 但传输页明明有自己的任务筛选框（`#v2-cs-tasks-q`），
   * 在传输页按 `/` 却被**踢到另一个页面**（2026-12-12 实测）。约定：页面用
   * `data-page-search` 声明自己的搜索框，`/` 就近聚焦；没有声明的页回落文件页搜索。
   */
  function focusSearch() {
    var local = null;
    var nodes = document.querySelectorAll('[data-page-search]');
    for (var i = 0; i < nodes.length; i += 1) {
      if (nodes[i].getClientRects().length > 0) { local = nodes[i]; break; }
    }
    if (local) {
      local.focus();
      if (local.select) { local.select(); }
      say('已聚焦筛选框');
      return;
    }
    if ((window.location.hash || '').indexOf('#/files') !== 0) { goRoute('files'); }
    setTimeout(function () {
      var s = el('v2-search');
      if (s) { s.focus(); s.select(); }
    }, 0);
  }

  function onKeyDown(ev) {
    var mod = ev.metaKey || ev.ctrlKey;
    if (ev.altKey && !mod && /^[1-9]$/.test(ev.key)) {
      ev.preventDefault();
      selectSectionByIndex(Number(ev.key) - 1);
      return;
    }
    if (ev.altKey && !mod && (ev.key === 'ArrowRight' || ev.key === 'ArrowLeft')) {
      ev.preventDefault();
      cycleSection(ev.key === 'ArrowRight' ? 1 : -1);
      return;
    }
    if (mod && (ev.key === 'k' || ev.key === 'K')) {
      ev.preventDefault();
      openPalette();
      return;
    }
    if (palette.open) {
      if (ev.key === 'Escape') { ev.preventDefault(); closePalette(); return; }
      if (ev.key === 'ArrowDown') { ev.preventDefault(); palette.index = nextIndex(palette.index, palette.items.length, 1); renderPalette(); return; }
      if (ev.key === 'ArrowUp') { ev.preventDefault(); palette.index = nextIndex(palette.index, palette.items.length, -1); renderPalette(); return; }
      // Home/End：跳首/末项（combobox 的标准键位；此前只有 ↑↓，长列表里要按十几次）。
      if (ev.key === 'Home') { ev.preventDefault(); palette.index = 0; renderPalette(); return; }
      if (ev.key === 'End') { ev.preventDefault(); palette.index = Math.max(0, palette.items.length - 1); renderPalette(); return; }
      if (ev.key === 'Enter') { ev.preventDefault(); runCommand(); return; }
      return;
    }
    if (ev.key === 'Escape') {
      var help = el('v2-help');
      if (help && !help.hidden) { toggleHelp(false); announce('快捷键帮助已关闭'); }
      return;
    }
    if (isTyping(ev.target)) { return; }
    if (ev.key === '/') { ev.preventDefault(); focusSearch(); return; }
    if (ev.key === '?') { ev.preventDefault(); toggleHelp(); return; }
    if (ev.key === 'g' || ev.key === 'G') {
      pendingG = Date.now();
      return;
    }
    if (pendingG && Date.now() - pendingG < 900) {
      // `g` 后的目标键：与顶层路由一一对应（新增顶层路由必须同步这张表 + SHORTCUTS）。
      var map = { f: 'files', t: 'transfer', r: 'trash', c: 'console', s: 'system' };
      var target = map[String(ev.key).toLowerCase()];
      if (target) { ev.preventDefault(); pendingG = 0; goRoute(target); return; }
    }
    var spec = listSpec();
    if (spec.rows) {
      // Ctrl/Cmd+A 全选：目标控件由**当前路由**声明（`listSpec().selectAll`）。
      // 历史缺陷：2026-12-10 在传输页勾中隐藏的文件表；2026-12-12 在回收站/事项页
      // 仍勾隐藏文件表并播报「已全选」⇒ 现在没有该能力的页**不拦**（交还浏览器默认）。
      if (mod && (ev.key === 'a' || ev.key === 'A')) {
        var all = spec.selectAll ? document.getElementById(spec.selectAll) : null;
        if (all) {
          ev.preventDefault();
          all.checked = true;
          all.dispatchEvent(new Event('change', { bubbles: true }));
          announce(spec.scope === 'tasks' ? '已全选当前页任务' : '已全选');
        }
        return;
      }
      // Delete/Backspace 只在**声明了批量删除**的页生效（当前仅文件页）：
      // 任务/回收站/事项都没有「删除所选」语义，此前会误触发文件页的「删除所选」。
      if (spec.batchDelete && (ev.key === 'Delete' || ev.key === 'Backspace')) {
        var batch = document.getElementById(spec.batchDelete);
        if (batch && !batch.disabled) {
          ev.preventDefault();
          batch.click();
        }
        return;
      }
      if (ev.key === 'j') { ev.preventDefault(); moveRow(1); return; }
      if (ev.key === 'k') { ev.preventDefault(); moveRow(-1); return; }
      // **方向键行导航**（2026-12-11）：此前只有 vim 风格的 j/k，绝大多数用户会按 ↑/↓ 却毫无反应。
      // 只在**已经有键盘行**时接管（否则 ↑/↓ 必须留给页面滚动 —— 抢走滚动是更糟的体验）。
      if ((ev.key === 'ArrowDown' || ev.key === 'ArrowUp') && focusedRow()) {
        ev.preventDefault();
        moveRow(ev.key === 'ArrowDown' ? 1 : -1);
        return;
      }
      // Home / End：长列表（几十上百行）里回到首/末行，比连按几十次 j 现实。
      if ((ev.key === 'Home' || ev.key === 'End') && focusedRow()) {
        ev.preventDefault();
        var all = activeRows();
        focusRowAt(ev.key === 'Home' ? 0 : all.length - 1);
        return;
      }
      if (ev.key === 'x') { ev.preventDefault(); toggleRowSelection(); return; }
      // Enter 在原生控件上（复选框切换 / 按钮激活 / 链接跳转）有自己的语义，不能被我们抢走。
      if (ev.key === 'Enter' && !isFormControl(ev.target) && focusedRow()) { ev.preventDefault(); openRow(); return; }
    }
  }

  function init() {
    var density = null;
    try { density = localStorage.getItem(DENSITY_KEY); } catch (e) { density = null; }
    applyDensity(density);

    var dbtn = el('v2-density-toggle');
    if (dbtn) { dbtn.addEventListener('click', toggleDensity); }
    var openBtn = el('v2-cmdk-open');
    if (openBtn) { openBtn.addEventListener('click', openPalette); }

    var input = el('v2-cmdk-input');
    if (input) {
      input.addEventListener('input', function () {
        palette.items = filterCommands(commandItems(), input.value);
        palette.index = 0;
        renderPalette();
      });
    }
    var back = el('v2-cmdk-back');
    if (back) { back.addEventListener('click', closePalette); }
    var helpBack = el('v2-help-back');
    if (helpBack) { helpBack.addEventListener('click', function () { toggleHelp(false); }); }
    var help = el('v2-help');
    if (help) {
      Array.prototype.forEach.call(help.querySelectorAll('[data-close-help]'), function (b) {
        b.addEventListener('click', function () { toggleHelp(false); });
      });
    }
    // 命令面板也必须跟路由：关闭后切路由会**留在新页面上**（2026-12-13 实测）。
    var dAway = (typeof window !== 'undefined') ? window.v2dom : null;
    if (dAway && dAway.onRouteAway) {
      dAway.onRouteAway(function () { if (palette.open) { closePalette(); } });
    }
    document.addEventListener('keydown', onKeyDown);
  }

  init();
})();
