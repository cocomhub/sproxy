// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 回收站：GET /api/trash（多卷汇总）、POST /api/trash/restore、POST /api/trash/empty。
// 条目 trash_rel 是恢复所需路径；volume 用于跨卷定位。
'use strict';

(function () {

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  var api = typeof window === 'undefined' ? null : window.v2api;
  var VOL_KEY = 'sproxy_v2_trash_volume';
  var allEntries = [];

  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */


  /** 当前卷筛选（空 = 全部）；跨重渲染保持（localStorage）。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  function currentVolume() {
    try { return localStorage.getItem(VOL_KEY) || ''; } catch (e) { return ''; }
  }

  function setVolume(v) {
    try {
      if (v) { localStorage.setItem(VOL_KEY, v); } else { localStorage.removeItem(VOL_KEY); }
    } catch (e) { /* 忽略 */ }
  }

  /** 渲染卷下拉（保持用户选择；卷消失时回落「全部」）。 */
  function renderVolumeOptions(entries) {
    var sel = el('v2-trash-volume');
    if (!sel) { return; }
    var vols = volumeOptions(entries);
    var keep = currentVolume();
    if (keep && vols.indexOf(keep) < 0) { keep = ''; setVolume(''); }
    sel.textContent = '';
    var all = document.createElement('option');
    all.value = ''; all.textContent = '全部卷';
    sel.appendChild(all);
    vols.forEach(function (v) {
      var o = document.createElement('option');
      o.value = v; o.textContent = v;
      sel.appendChild(o);
    });
    sel.value = keep;
    sel.hidden = vols.length <= 1;  // 只有一个卷时下拉无意义
  }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 状态横幅：唯一实现 `v2/banner.js`（`bind` 固定目标 ⇒ 参数顺序只有一种）。 */
  var banner = (typeof window !== 'undefined' && window.v2banner) ?
    window.v2banner.bind('v2-trash-state') : function () {};

  /**
   * trashDisplayName：回收站展示名与文件列表口径一致。
   * 服务端 `name` 是卷根相对路径（恒以内部桶 `user/` 开头，如 `user/dir/a.txt`），
   * 而文件列表显示的是用户桶内相对路径（`dir/a.txt`）——直接把 `user/` 展示给用户会让
   * 同一文件在回收站与文件页「名字不同」（2026-12-15 真机实测），只剥一层前缀。
   */
  function trashDisplayName(name) {
    var s = String(name || '');
    return s.indexOf('user/') === 0 ? s.slice(5) : s;
  }

  function normalizeEntries(body) {
    var list = body && Array.isArray(body.entries) ? body.entries : [];
    return list.filter(Boolean).map(function (e) {
      var raw = e.name || '';
      var name = raw ? trashDisplayName(raw) : (e.trash_rel || '');
      return { rel: e.trash_rel || '', name: name, volume: e.volume || '' };
    });
  }

  /**
   * 汇总视图的卷下拉选项（保持首次出现序，去重）。
   * @param {Array<{volume:string}>} entries
   * @returns {string[]}
   */
  function volumeOptions(entries) {
    var seen = [];
    (entries || []).forEach(function (e) {
      var v = (e && e.volume) || '';
      if (v && seen.indexOf(v) < 0) { seen.push(v); }
    });
    return seen;
  }

  /** 按卷筛选（vol 为空 ⇒ 全部）。 */
  function filterByVolume(entries, vol) {
    var list = entries || [];
    if (!vol) { return list; }
    return list.filter(function (e) { return ((e && e.volume) || '') === vol; });
  }

  /**
   * Go duration 字符串 → 人类可读保留期（'168h0m0s' → '7 天'）。
   * 解析失败返回 ''（调用方据此隐藏提示，**不编造**天数——页面曾写死「保留 30 天」）。
   * @param {string} raw
   * @returns {string}
   */
  function formatRetention(raw) {
    var s = String(raw || '').trim();
    if (!s) { return ''; }
    var m = /^(?:(-?\d+)h)?(?:(-?\d+)m)?(?:(-?\d+)s)?$/.exec(s);
    if (!m || (m[1] === undefined && m[2] === undefined && m[3] === undefined)) { return ''; }
    var sec = (Number(m[1] || 0) * 3600) + (Number(m[2] || 0) * 60) + Number(m[3] || 0);
    if (!(sec > 0)) { return ''; }
    if (sec % 86400 === 0) { return (sec / 86400) + ' 天'; }
    if (sec % 3600 === 0) { return (sec / 3600) + ' 小时'; }
    if (sec % 60 === 0) { return (sec / 60) + ' 分钟'; }
    return sec + ' 秒';
  }

  /** markRowRefocus 登记「重渲染后焦点回列表」（dom.markRefocus 的唯一入口）。 */
  /**
   * inflightGuard 写操作在途保护（唯一实现 `v2/inflight.js`）。
   *
   * 为什么需要（2026-12-07，人工使用体验）：回收站的「恢复」「彻底删除」是**行内按钮**，
   * 点下去到列表刷新之间没有任何反馈 ⇒ 慢网络下用户会连点：第二次请求必然失败（404/已不存在），
   * 页面弹出「恢复失败」的红条 —— 但**第一次其实成功了**，用户看到的是假失败。
   */
  // **必须透传 opts**：本地 2 参包装会把 `{ label: '处理中…' }` 静默丢掉，
  // 于是按钮只变灰、文案不变（实测：卷「刷新」按钮忙碌时仍显示「刷新」，
  // 用户以为没反应 ⇒ 连点 ⇒ 重复全量重扫）。这里直接委托唯一实现。
  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  function markRowRefocus() {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.markRefocus) { d.markRefocus('#v2-trash-body'); }
  }

  function render(entries) {
    var tbody = el('v2-trash-body');
    if (!tbody) { return; }
    allEntries = entries || [];
    var vol = currentVolume();
    renderVolumeOptions(allEntries);
    var rows = filterByVolume(allEntries, vol);
    tbody.textContent = '';
    // 行键盘导航（2026-12-11）：回收站此前完全没有行光标 —— `j/k` 在别的页有效、到这一页静默失效，
    // 且行上没有 `data-name`，通用实现也找不到它们。这里补上键与可读标签。
    var keepRow = (function () {
      var d = (typeof window !== 'undefined') ? window.v2dom : null;
      return (d && d.rowFocusKey) ? d.rowFocusKey(tbody, 'data-name') : null;
    })();
    rows.forEach(function (e) {
      var tr = document.createElement('tr');
      tr.setAttribute('data-name', e.rel || e.name || '');
      tr.setAttribute('data-row-label', (e.volume ? e.volume + ' / ' : '') + (e.name || ''));
      var name = document.createElement('td');
      // `clip`：回收站里可能是深路径下的长文件名（rel 更长）⇒ 不换行会把「恢复/彻底删除」挤出屏幕。
      name.className = 'mono name clip'; name.textContent = e.name; name.title = e.rel;
      name.setAttribute('data-i18n-skip', ''); // 路径是数据
      name.setAttribute('data-label', '名称');
      tr.appendChild(name);
      var vol = document.createElement('td');
      vol.setAttribute('data-label', '卷');
      if (e.volume) {
        var pill = document.createElement('span');
        pill.className = 'pill pill-info'; pill.textContent = e.volume;
        vol.appendChild(pill);
      } else { vol.textContent = '—'; vol.className = 'muted'; }
      tr.appendChild(vol);
      var act = document.createElement('td');
      act.className = 'r actions';
      var btn = document.createElement('button');
      btn.type = 'button'; btn.className = 'btn btn-ghost btn-sm'; btn.textContent = '恢复';
      btn.setAttribute('aria-label', '恢复 ' + e.rel);
      btn.setAttribute('data-trash-restore', e.rel);
      btn.addEventListener('click', inflightGuard(btn, function () { return restore(e); }));
      act.appendChild(btn);
      // 单条彻底删除：回收站内的删除**恒为硬删**（不受「默认删除方式」影响）。
      var del = document.createElement('button');
      del.type = 'button'; del.className = 'btn btn-ghost btn-sm'; del.textContent = '彻底删除';
      del.setAttribute('data-trash-purge', e.rel);
      del.addEventListener('click', inflightGuard(del, function () { return purge(e); }));
      act.appendChild(del);
      tr.appendChild(act);
      tbody.appendChild(tr);
    });
    var hint = el('v2-trash-empty-hint');
    if (hint) {
      // 按卷筛选后为空 ≠ 回收站为空（用户会以为已被清空）。
      var tDom = (typeof window !== 'undefined') ? window.v2dom : null;
      var tHint = (vol && tDom && tDom.emptyFilterHint)
        ? tDom.emptyFilterHint('条目', {
          filtered: true,
          onClear: function () {
            setVolume('');
            var sel = el('v2-trash-volume'); if (sel) { sel.value = ''; }
            render(allEntries);
          }
        }) : null;
      if (tHint && tDom) { tDom.applyEmptyHint(hint, tHint); }
      hint.hidden = rows.length > 0;
    }
    var rDomK = (typeof window !== 'undefined') ? window.v2dom : null;
    if (rDomK && rDomK.setRowFocus) { rDomK.setRowFocus(tbody, 'data-name', keepRow); }
    // 计数文案：缓存数据后由 `renderTrashCount()` 生成 —— 切语言时要能**只重写这段文本**
    // （整表重建会丢焦点/滚动；不重写则运行中切到英文会留中文，实测）。
    lastCount = { shown: rows.length, total: allEntries.length, vol: vol };
    renderTrashCount();
    // 行内动作（恢复/彻底删除/清空）会整表重渲染 ⇒ 渲染完把焦点放回列表（否则落回 body）。
    var rDom = (typeof window !== 'undefined') ? window.v2dom : null;
    if (rDom && rDom.applyRefocus) { rDom.applyRefocus(); }
    try {
      document.dispatchEvent(new CustomEvent('v2:badge', { detail: { route: 'trash', count: entries.length } }));
      document.dispatchEvent(new CustomEvent('v2:subtitle', {
        detail: { route: 'trash', text: '/ ' + entries.length + ' 个可恢复文件' }
      }));
    } catch (e) { /* 忽略 */ }
  }

  // lastCount：最近一次渲染的计数数据（切语言时只重写这段文本，不重建表）。
  var lastCount = null;

  /** renderTrashCount 写「N / M 项（卷 X）」；两种形态都走整句模板（拼接句英文模式命不中词典）。 */
  function renderTrashCount() {
    var count = el('v2-trash-count');
    if (!count || !lastCount) { return; }
    count.textContent = lastCount.vol
      ? tpText('{{n}} / {{total}} 项（卷 {{vol}}）', { n: lastCount.shown, total: lastCount.total, vol: lastCount.vol })
      : tpText('{{n}} 项', { n: lastCount.total });
  }

  // 切语言后重算计数：`applyTexts` 只扫 DOM 现有文本，而这里是**模板产出**的
  // （查表命中的是原始中文整句，替换后已无法再被扫描翻译）。
  if (typeof window !== 'undefined') {
    window.addEventListener('v2:lang', function () { renderTrashCount(); });
  }

  // trashPartialNotice 是纯函数：某卷读不到时给出提示（否则空串）。
  //
  // 为什么必须提示（2026-12-04 读面契约）：回收站是「还剩什么」的唯一视图。某卷遍历失败时
  // 后端保留已收集条目并标 `partial` + `failed_volumes` —— 不提示的话，用户会以为
  // 「回收站里只有这些」（误以为已彻底删干净，或找不到要恢复的文件）。
  function trashPartialNotice(body) {
    if (!body || body.partial !== true) { return ''; }
    return '部分卷的回收站读取失败，下列条目可能不完整（可稍后刷新重试）';
  }

  function load() {
    if (!api) { return Promise.resolve(); }
    banner('');
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.loadingState) { d.loadingState('v2-trash-body', 'v2-trash-empty-hint', 3); }
    // 最新请求胜出（切换卷筛选/连续刷新时丢弃过期响应）—— 统一走 v2/latest.js。
    var tok = latestToken('trash');
    return api.json('GET', '/api/trash')
      .then(function (body) {
        if (tok.stale()) { return; }
        render(normalizeEntries(body));
        var notice = trashPartialNotice(body);
        if (notice) { banner(notice, 'warn'); }
      })
      .catch(function (e) {
        if (tok.stale()) { return; }
        render([]);
        // 失败 ≠ 空回收站：隐藏空态，避免「读取失败 + 暂无数据」矛盾并存。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-trash-empty-hint').unknown(); }
        banner(errText(e, '回收站读取'), 'warn', errTech(e));
      });
  }

  function restore(entry) {
    markRowRefocus();
    var q = '?file=' + encodeURIComponent(entry.rel);
    if (entry.volume) { q += '&volume=' + encodeURIComponent(entry.volume); }
    return api.json('POST', '/api/trash/restore' + q, {})
      .then(function () {
        if (window.v2toast) { window.v2toast('ok', '已恢复 ' + entry.name); }
        load();
        if (window.v2filesView) { window.v2filesView.load(); }
      })
      .catch(function (e) { banner(errText(e, '恢复'), 'warn', errTech(e)); });
  }

  /** 单条彻底删除（回收站内删除恒为硬删，不受「默认删除方式」影响）。 */
  function purge(entry) {
    markRowRefocus();
    // 与文件页删除共用「跳过二次确认」开关（它就是删除确认的一部分）。
    var skip = window.v2deleteMode && window.v2deleteMode.skipConfirm && window.v2deleteMode.skipConfirm();
    var go = function () {
      var q = '?file=' + encodeURIComponent(entry.rel);
      if (entry.volume) { q += '&volume=' + encodeURIComponent(entry.volume); }
      return api.json('DELETE', '/api/trash' + q)
        .then(function () {
          if (window.v2toast) { window.v2toast('ok', '已彻底删除 ' + entry.name); }
          load();
        })
        .catch(function (e) { banner(errText(e, '彻底删除'), 'warn', errTech(e)); });
    };
    if (skip) { return go(); }
    if (!window.v2confirm) { return; }
    window.v2confirm({
      title: '彻底删除？', message: '删除 ' + entry.name + ' 及其元数据，不可恢复。',
      okText: '彻底删除', danger: true
    }, go);
  }

  /**
   * 保留期提示取自 GET /api/config 的 `trash_retention`（实际生效值）。
   * 此前页面写死「保留 30 天」，而服务端默认是 7 天——文案与行为矛盾，属误导。
   * 读不到（老服务端/无权限）⇒ 保留**不含天数**的通用文案，绝不编造数字。
   */
  function loadRetention() {
    if (!api) { return; }
    api.json('GET', '/api/config')
      .then(function (cfg) {
        var human = formatRetention(cfg && cfg.trash_retention);
        var box = el('v2-trash-retention');
        if (box && human) {
          box.textContent = '删除的文件可在此恢复；超过 ' + human + ' 后由服务端自动清理。';
        }
      })
      .catch(function () { /* 保留通用文案 */ });
  }

  /**
   * emptyToastText 决定「清空回收站」后的提示文案。
   *
   * 服务端回 `removed`（**本次真正删除的条目数**，机器可判定）：0 条时必须说「本来就是空的」，
   * 否则用户无法区分「本来就没有」与「清了但没生效」。`removed` 缺失（旧服务端）⇒ 通用文案。
   */
  function emptyToastText(removed) {
    if (removed === 0) { return '回收站本来就是空的'; }
    if (typeof removed === 'number' && removed > 0) { return '已清空 ' + removed + ' 个条目'; }
    return '回收站已清空';
  }

  function emptyAll() {
    markRowRefocus();
    if (!window.v2confirm) { return; }
    window.v2confirm({
      title: '清空回收站？',
      message: '将清空全部卷的回收站条目，此操作不可撤销。',
      okText: '清空', danger: true
    }, function () {
    // **返回 Promise**：清空全部卷的回收站可能删除大量文件，期间对话框保持打开并禁用 Ok。
    return api.json('POST', '/api/trash/empty?all=1', {})
      .then(function (body) {
        // 说真话：用服务端的 `removed` 数量，而不是对空回收站也回一句「已清空」。
        if (window.v2toast) {
          window.v2toast('ok', emptyToastText(body && typeof body.removed === 'number' ? body.removed : null));
        }
        load();
      })
      .catch(function (e) { banner(errText(e, '清空'), 'warn', errTech(e)); });
    });
  }

  var inited = false;

  function init() {
    if (inited) { load(); return; }
    inited = true;
    var vol = el('v2-trash-volume');
    if (vol) {
      vol.addEventListener('change', function () {
        setVolume(vol.value);
        render(allEntries);
      });
    }
    var r = el('v2-trash-refresh'); if (r) { r.addEventListener('click', load); }
    loadRetention();
    var e = el('v2-trash-empty'); if (e) { e.addEventListener('click', emptyAll); }
    if (el('v2-trash-body')) { load(); }
  }

  function maybeInit() {
    if ((window.location.hash || '').indexOf('#/trash') === 0) { init(); }
  }

  if (typeof window !== 'undefined') {
    window.v2trash = { init: init, load: load };
    window.addEventListener('hashchange', maybeInit);
    maybeInit();
  }
  // 模板替换的唯一实现在 `v2/dom.js`（`tp`）：**node 单测里也要能拿到同一实现**，
  // 所以显式 require（浏览器侧走 window.v2dom）。
  var domRef = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom
    : (typeof require === 'function' ? require('./dom.js') : null);
  var tpText = domRef ? domRef.tp : function (tpl) { return String(tpl == null ? '' : tpl); };

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {
      normalizeEntries: normalizeEntries,
      trashDisplayName: trashDisplayName,
      volumeOptions: volumeOptions,
      filterByVolume: filterByVolume,
      formatRetention: formatRetention,
      emptyToastText: emptyToastText,
      trashPartialNotice: trashPartialNotice
    };
  }
})();
