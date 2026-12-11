// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台通知分区：历史（GET /api/notify/history）+ 渠道自检（POST /api/notify/test）。
// 未启用 notify 时服务端返回 400「notify 未启用」⇒ 分区展示降级提示，不影响其它分区。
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
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 状态横幅：渲染实现统一在 v2/banner.js（`window.v2banner.show`）。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  function banner(text, kind, tech) {
    if (window.v2banner) { window.v2banner.show(el('v2-nt-state'), text, { kind: kind, tech: tech }); return; }
    var box = el('v2-nt-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function statusPill(status) {
    var s = document.createElement('span');
    var cls = status === 'sent' ? 'pill-ok' : (status === 'failed' ? 'pill-bad' : 'pill-mute');
    s.className = 'pill ' + cls;
    s.textContent = status || '—';
    return s;
  }

  /** 服务端 HistoryEntry 未带 json tag ⇒ 键为首字母大写；两种形态都兼容。 */
  function field(e, name) {
    if (!e) { return ''; }
    var lower = name.charAt(0).toLowerCase() + name.slice(1);
    return e[lower] !== undefined ? e[lower] : (e[name] !== undefined ? e[name] : '');
  }

  function normalizeEntries(body) {
    var list = body && Array.isArray(body.entries) ? body.entries : [];
    return list.filter(Boolean).map(function (e) {
      return {
        ts: field(e, 'TS'), action: field(e, 'Action'), object: field(e, 'Object'),
        channel: field(e, 'Channel'), status: field(e, 'Status'), detail: field(e, 'Detail')
      };
    });
  }

  function render(entries) {
    var tbody = el('v2-nt-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    entries.forEach(function (e) {
      var tr = document.createElement('tr');
      var t = document.createElement('td'); t.className = 'num';
      t.textContent = e.ts ? fmt.formatTime(Date.parse(e.ts)) : '—';
      tr.appendChild(t);
      [e.action, e.object, e.channel].forEach(function (v) {
        var td = document.createElement('td');
        td.className = 'mono'; td.textContent = v || '—';
        tr.appendChild(td);
      });
      var st = document.createElement('td'); st.appendChild(statusPill(e.status));
      tr.appendChild(st);
      var dt = document.createElement('td'); dt.className = 'muted'; dt.textContent = e.detail || '';
      tr.appendChild(dt);
      tbody.appendChild(tr);
    });
    var empty = el('v2-nt-empty');
    if (empty) { empty.hidden = entries.length > 0; }
  }

  // T 走 i18n 词典（无 v2i18n 时原样返回中文，便于 node 单测）。
  function T(k) { return (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.t) ? window.v2i18n.t(k) : k; }

  // historyNotice 是纯函数：仅在服务端标注 truncated 时给出提示文案（否则空串）。
  // 为什么必须提示：历史是有界 ring（最近 200 条），limit 只截取本页 —— 不提示的话
  // 「只给了最近 N 条」会被读成「这就是全部」。
  function historyNotice(body) {
    return body && body.truncated === true ? '仅显示最近一批通知记录（更早的未显示）' : '';
  }

  function load(keepBanner) {
    if (!keepBanner) { banner(''); }
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.loadingState) { d.loadingState('v2-nt-body', 'v2-nt-empty', 6); }
    var tok = latestToken('notify');
    return api.json('GET', '/api/notify/history?limit=100')
      .then(function (body) {
             if (tok.stale()) { return; }
             render(normalizeEntries(body));
             var notice = historyNotice(body);
             if (notice) { banner(T(notice)); } })
      .catch(function (e) { render([]);
        // 失败 ≠ 没有记录：隐藏空态，避免「读取失败 + 暂无数据」两个矛盾结论并存。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-nt-empty').unknown(); } banner(errText(e, '通知读取'), 'warn', errTech(e)); });
  }

  function testChannels() {
    banner('');
    api.json('POST', '/api/notify/test')
      .then(function (body) {
        var results = (body && body.results) || {};
        var names = Object.keys(results);
        if (!names.length) { banner('未注册任何通知渠道（服务端 notify.channels 为空）。'); return; }
        banner(names.map(function (n) { return n + ': ' + results[n]; }).join(' · '),
          names.some(function (n) { return String(results[n]).indexOf('ok') !== 0; }) ? 'warn' : '');
        load(true);
      })
      .catch(function (e) { banner(errText(e, '渠道自检'), 'warn', errTech(e)); });
  }

  var inited = false;

  function init() {
    if (inited) { load(); return; }
    inited = true;
    var t = el('v2-nt-test'); if (t) { t.addEventListener('click', testChannels); }
    var r = el('v2-nt-refresh'); if (r) { r.addEventListener('click', load); }
    if (el('v2-nt-body')) { load(); }
  }

  if (typeof window !== 'undefined') { window.v2notify = { init: init, load: load }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { normalizeEntries: normalizeEntries, field: field, historyNotice: historyNotice };
  }
})();
