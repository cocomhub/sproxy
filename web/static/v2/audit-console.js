// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台审计分区：过滤（动作/主体/卷/起始时间/条数）+ 列表 + NDJSON 导出。
// 读面即 GET /api/audit（条目倒序）与 GET /api/audit/export（正序全量）。
'use strict';

(function () {

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  var api = typeof window === 'undefined' ? null : window.v2api;
  var fmt = typeof window === 'undefined' ? null : window.sharedFormat;
  var upload = (typeof window !== 'undefined' && window.v2auditUpload) ? window.v2auditUpload : null;

  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */


  /** 由过滤状态构造 query（空值省略；时间转 RFC3339）。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  function buildQuery(state, timeKey) {
    var s = state || {};
    var parts = [];
    var add = function (k, v) {
      if (v === undefined || v === null) { return; }
      var t = String(v).trim();
      if (!t) { return; }
      parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(t));
    };
    add('action', s.action);
    add('actor', s.actor);
    add('volume', s.volume);
    add(timeKey || 'since', s.since);
    add('limit', s.limit);
    return parts.join('&');
  }

  function normalizeEvents(body) {
    if (!body || !Array.isArray(body.events)) { return []; }
    return body.events.filter(function (e) { return e && e.ts; });
  }

  // 审计结果是**协议枚举**（`pkg/audit` 的 Result：success/denied/error/pending）：
  // 唯一实现 + 中文文案（2026-12-04 审计：此前原样显示英文，且汇总表把 `error` 当「其它」
  // 渲染成中性灰 —— 失败看得像没发生）。未登记取值原样返回（新增结果立刻可见）。
  var RESULT_LABELS = { success: '成功', denied: '已拒绝', error: '失败', pending: '进行中' };

  function resultLabel(result) {
    if (!result) { return '—'; }
    var zh = RESULT_LABELS[result];
    return zh ? T(zh) : String(result);
  }

  // resultClass 返回徽标样式类：成功=绿 / 拒绝=黄 / 失败与未知=红 / 进行中=中性。
  function resultClass(result) {
    if (result === 'success') { return 'pill-ok'; }
    if (result === 'denied') { return 'pill-warn'; }
    if (result === 'pending') { return 'pill-mute'; }
    return 'pill-bad';
  }

  // T 走 i18n 词典（无 v2i18n 时原样返回中文，便于 node 单测）。
  function T(k) { return (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.t) ? window.v2i18n.t(k) : k; }

  function resultPill(result) {
    var span = document.createElement('span');
    span.className = 'pill ' + resultClass(result);
    span.textContent = resultLabel(result);
    return span;
  }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 状态横幅：唯一实现 `v2/banner.js`（`bind` 固定目标 ⇒ 参数顺序只有一种）。 */
  var banner = (typeof window !== 'undefined' && window.v2banner) ?
    window.v2banner.bind('v2-au-state') : function () {};

  /** showPartial 提示「审计历史不完整」（服务端 partial + partial_reasons）。 */
  function showPartial(reasons) {
    var extra = (reasons || []).join('；');
    var msg = extra
      ? ('审计历史读取不完整：' + extra + '（结果可能缺少部分事件）')
      : '审计历史读取不完整（结果可能缺少部分事件）';
    banner(msg, 'warn');
  }

  function render(events) {
    var tbody = el('v2-au-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    events.forEach(function (e) {
      var tr = document.createElement('tr');
      var cells = [
        fmt.formatTime(Date.parse(e.ts)),
        e.action || '—',
        e.actor || '—',
        e.volume || '—',
        (e.object_type || '') + (e.object ? ': ' + e.object : ''),
        e.detail || ''
      ];
      cells.forEach(function (text, i) {
        var td = document.createElement('td');
        td.textContent = text;
        if (i === 0 || i === 1) { td.className = 'mono'; }
        if (i === 5) { td.className = 'muted'; td.title = text; }
        tr.appendChild(td);
      });
      var st = document.createElement('td');
      st.appendChild(resultPill(e.result));
      tr.appendChild(st);
      tbody.appendChild(tr);
    });
    var empty = el('v2-au-empty');
    if (empty) { empty.hidden = events.length > 0; }
  }

  function isoOrEmpty(v) {
    if (!v) { return ''; }
    var d = new Date(v);
    return isNaN(d.getTime()) ? '' : d.toISOString();
  }

  function readState() {
    var since = (el('v2-au-since') || {}).value || '';
    return {
      action: (el('v2-au-action') || {}).value || '',
      actor: (el('v2-au-actor') || {}).value || '',
      volume: (el('v2-au-volume') || {}).value || '',
      // datetime-local 无时区 ⇒ 视为本地时间，转 RFC3339（带偏移）。
      since: isoOrEmpty(since),
      limit: (el('v2-au-limit') || {}).value || '100'
    };
  }

  /**
   * syncHash 把当前筛选写进 URL（`#/system/audit?action=…&limit=…`）。
   *
   * 为什么（2026-12-12 实测）：文件搜索（#2276）与传输筛选都已进 URL，只有审计筛选留在内存里
   * —— 刷新页面 / 复制链接 / 后退回来筛选全丢，用户会以为「筛选没生效」。同一族功能必须同口径。
   */
  function syncHash() {
    var st = readState();
    var q = [];
    ['action', 'actor', 'volume', 'since', 'limit'].forEach(function (k) {
      var v = st[k];
      // 默认值不入 URL（`limit=100` 是默认）：保持短链，且与 paneHash「默认项省略」一致。
      if (!v) { return; }
      if (k === 'limit' && String(v) === '100') { return; }
      q.push(encodeURIComponent(k) + '=' + encodeURIComponent(v));
    });
    var target = '#/system/audit' + (q.length ? '?' + q.join('&') : '');
    try { history.replaceState(null, '', target); } catch (e) { /* file:// */ }
  }

  /**
   * applyParams 用 URL 参数回填筛选表单（首帧/前进后退）。
   * `since` 服务端是 RFC3339，`datetime-local` 要本地时间 `YYYY-MM-DDTHH:mm`。
   */
  function applyParams(params) {
    var p = params || {};
    var set = function (id, v) { var n = el(id); if (n) { n.value = v; } };
    set('v2-au-action', p.action || '');
    set('v2-au-actor', p.actor || '');
    set('v2-au-volume', p.volume || '');
    set('v2-au-limit', p.limit || '100');
    var since = '';
    if (p.since) {
      var d = new Date(p.since);
      if (!isNaN(d.getTime())) {
        var pad = function (n) { return (n < 10 ? '0' : '') + n; };
        since = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) +
          'T' + pad(d.getHours()) + ':' + pad(d.getMinutes());
      }
    }
    set('v2-au-since', since);
  }

  var loading = false;
  var reloadQueued = false;

  // setView 切换「上传记录（可观测视图）/ 审计事件（通用表）」。
  // 只隐藏/显示同页两块，不改变路由语义（URL action=upload 即上传页签）。
  function setView(mode) {
    var upMode = mode === 'upload';
    var up = el('v2-au-upload-panel');
    if (up) { up.hidden = !upMode; }
    var gen = el('v2-au-audit-panel');
    if (gen) { gen.hidden = upMode; }
    var q = el('v2-au-q');
    if (q) { q.hidden = !upMode; }
    var act = el('v2-au-action');
    if (act) { act.hidden = upMode; }
    var tabUp = el('v2-au-tab-upload');
    if (tabUp) { tabUp.setAttribute('aria-selected', upMode ? 'true' : 'false'); }
    var tabAu = el('v2-au-tab-audit');
    if (tabAu) { tabAu.setAttribute('aria-selected', upMode ? 'false' : 'true'); }
    if (upMode && upload) { upload.init(); }
  }

  function load() {
    if (loading) { reloadQueued = true; return; }
    loading = true;
    reloadQueued = false;
    banner('');
    var st = readState();
    var upMode = st.action === 'upload';
    setView(upMode ? 'upload' : 'audit');
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (upMode) {
      if (upload) { upload.showLoading(); }
      else if (d && d.loadingState) { d.loadingState('v2-au-upload-body', 'v2-au-upload-empty', 7); }
    } else if (d && d.loadingState) {
      d.loadingState('v2-au-body', 'v2-au-empty', 6);
    }
    var q = buildQuery(st);
    var tok = latestToken('audit');
    api.json('GET', '/api/audit' + (q ? '?' + q : ''))
      .then(function (body) {
      if (tok.stale()) { return; }
      // 读面契约：服务端标 partial ⇒ 历史不完整（热段/冷段读取失败被跳过）。
      // 审计场景尤其危险：少一段会被当成「当时没发生」，所以必须在列表上方说清。
      if (body && body.partial) { showPartial(body.partial_reasons || []); }
      // 读面契约：limit 截断 ⇒ 还有更早的历史（`total` 只是本次条数，别让人以为「就这些」）。
      if (body && body.truncated) {
        banner('还有更早的审计记录（当前只显示最近 ' + (body.total || 0) + ' 条）——可缩小时间范围或增大 limit', 'warn');
      }
      if (upMode) {
        if (upload) { upload.render(body); }
      } else {
        render(normalizeEvents(body));
      } })
      .catch(function (e) {
        if (upMode) {
          if (upload) { upload.renderError(); }
        } else {
          render([]);
        }
        // 失败 ≠ 没有记录：隐藏空态，避免「读取失败 + 暂无数据」两个矛盾结论并存。
        var domErr = (typeof window !== 'undefined') ? window.v2dom : null;
        if (domErr && domErr.emptyGate) {
          domErr.emptyGate(upMode ? 'v2-au-upload-empty' : 'v2-au-empty').unknown();
        }
        banner(errText(e, '审计读取'), 'warn', errTech(e));
      })
      .then(function () {
        loading = false;
        if (reloadQueued) { reloadQueued = false; load(); }
      });
  }

  function exportNdjson() {
    var q = buildQuery(readState(), 'after_ts');
    banner('');
    api.request('GET', '/api/audit/export' + (q ? '?' + q : ''))
      .then(api.ensureOk)
      .then(function (resp) { return resp.blob(); })
      .then(function (blob) {
        var url = URL.createObjectURL(blob);
        var a = document.createElement('a');
        a.href = url;
        // 服务端 /api/audit/export 返回 JSON 数组（时间正序），扩展名保持一致。
        a.download = 'audit-' + new Date().toISOString().slice(0, 10) + '.json';
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(function () { URL.revokeObjectURL(url); }, 2000);
        if (window.v2toast) { window.v2toast('ok', '已导出审计 JSON'); }
      })
      .catch(function (e) {
        // 导出失败要能**归因到这次点击**：`errText` 对 403 会归一成同一句权限提示，
        // 与进页面时的加载错误一字不差 ⇒ 用户点了「导出」却看不出发生了什么（2026-12-12 实测）。
        var I = (typeof window !== 'undefined') ? window.v2i18n : null;
        var inner = errText(e, '导出');
        var tpl = '导出失败：{{msg}}';
        banner((I && I.tp) ? I.tp(tpl, { msg: inner }) : tpl.replace('{{msg}}', inner), 'warn', errTech(e));
      });
  }

  var inited = false;

  function init(params) {
    if (params) { applyParams(params); }
    if (inited) { load(); return; }
    inited = true;
    if (upload) { upload.init(); }
    var apply = el('v2-au-apply');
    if (apply) {
      apply.addEventListener('click', function () {
        syncHash();   // 筛选入 URL：刷新/分享/后退都还过滤得住
        load();
      });
    }
    var reset = el('v2-au-reset');
    if (reset) {
      reset.addEventListener('click', function () {
        var wasUpload = (readState().action === 'upload');
        ['v2-au-actor', 'v2-au-volume', 'v2-au-since'].forEach(function (id) {
          var n = el(id); if (n) { n.value = ''; }
        });
        var act = el('v2-au-action');
        if (act) { act.value = wasUpload ? 'upload' : ''; }
        var lim = el('v2-au-limit'); if (lim) { lim.value = '100'; }
        if (upload) { upload.resetLocal(); }
        syncHash();
        load();
      });
    }
    var tabUp = el('v2-au-tab-upload');
    if (tabUp) {
      tabUp.addEventListener('click', function () {
        var act = el('v2-au-action'); if (act) { act.value = 'upload'; }
        setView('upload');
        syncHash();
        load();
      });
    }
    var tabAu = el('v2-au-tab-audit');
    if (tabAu) {
      tabAu.addEventListener('click', function () {
        var act = el('v2-au-action'); if (act && act.value === 'upload') { act.value = ''; }
        setView('audit');
        syncHash();
        load();
      });
    }
    var exp = el('v2-au-export'); if (exp) { exp.addEventListener('click', exportNdjson); }
    var tbody = el('v2-au-body');
    if (tbody) { load(); }
  }

  if (typeof window !== 'undefined') { window.v2audit = { init: init, load: load, buildQuery: buildQuery, normalizeEvents: normalizeEvents, resultLabel: resultLabel, resultClass: resultClass }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { buildQuery: buildQuery, normalizeEvents: normalizeEvents, resultLabel: resultLabel, resultClass: resultClass };
  }
})();
