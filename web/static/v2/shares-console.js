// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台「分享」分区：全部分享链接列表（状态/口令/一次性/水印）+ 复制 + 撤销。
// 旧页有「管理分享」全局视图，v2 此前只能在单文件检查器里看该文件的链接 —— 页面级缺口补齐。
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
    if (window.v2banner) { window.v2banner.show(el('v2-sh-banner'), text, { kind: kind, tech: tech }); return; }
    var box = el('v2-sh-banner');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  /** 归一分享项：服务端 GET /api/shares 的字段 + 派生的「有无口令/剩余次数」。 */
  function normalizeShares(body) {
    var list = body && Array.isArray(body.shares) ? body.shares : [];
    return list.filter(function (s) { return s && s.token; }).map(function (s) {
      var max = Number(s.max_downloads) || 0;
      var used = Number(s.downloads) || 0;
      return {
        token: s.token, filename: s.filename || '', volume: s.volume || '',
        createdAt: s.created_at || '', expiresAt: s.expires_at || '',
        maxDownloads: max, downloads: used, oneTime: !!s.one_time,
        readonly: !!s.readonly, watermark: s.watermark || '',
        expired: !!s.expired,
        hasPassword: !!s.password_protected
      };
    });
  }

  /** 状态标签与 pill 类（口令保护不一定过期，单独一维）。 */
  function statusOf(s) {
    if (s.expired) { return { text: '已失效', cls: 'pill-mute' }; }
    if (s.oneTime) { return { text: '一次性', cls: 'pill-warn' }; }
    return { text: '有效', cls: 'pill-ok' };
  }

  function matches(s, filter) {
    if (!filter) { return true; }
    if (filter === 'active') { return !s.expired; }
    if (filter === 'expired') { return s.expired; }
    if (filter === 'ot') { return s.oneTime; }
    if (filter === 'pw') { return s.hasPassword; }
    return true;
  }

  function render(all) {
    var tbody = el('v2-sh-body');
    if (!tbody) { return; }
    var filter = ((el('v2-sh-state') || {}).value) || '';
    var list = all.filter(function (s) { return matches(s, filter); });
    tbody.textContent = '';
    list.forEach(function (s) {
      var tr = document.createElement('tr');
      var name = document.createElement('td');
      name.className = 'mono';
      name.textContent = s.filename || '—';
      tr.appendChild(name);

      var vol = document.createElement('td');
      vol.textContent = s.volume || '—';
      tr.appendChild(vol);

      var st = document.createElement('td');
      var info = statusOf(s);
      var pill = document.createElement('span');
      pill.className = 'pill ' + info.cls;
      pill.textContent = info.text;
      st.appendChild(pill);
      if (s.hasPassword) {
        var pw = document.createElement('span');
        pw.className = 'pill pill-info';
        pw.style.marginLeft = '4px';
        pw.textContent = '口令';
        st.appendChild(pw);
      }
      tr.appendChild(st);

      var dl = document.createElement('td');
      dl.className = 'r num';
      dl.textContent = String(s.downloads) + (s.maxDownloads > 0 ? '/' + s.maxDownloads : '');
      tr.appendChild(dl);

      var exp = document.createElement('td');
      exp.className = 'num muted';
      exp.textContent = s.expiresAt && fmt ? fmt.formatTime(Date.parse(s.expiresAt)) : '—';
      tr.appendChild(exp);

      var act = document.createElement('td');
      act.className = 'r actions';
      act.appendChild(btn('复制', function () { copyLink(s); }));
      act.appendChild(btn('撤销', function () { revoke(s); }));
      tr.appendChild(act);

      tbody.appendChild(tr);
    });
    var empty = el('v2-sh-empty');
    if (empty) { empty.hidden = list.length > 0; }
    // 撤销会让列表重渲染 ⇒ 渲染完把焦点放回列表（否则落回 body）。
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.applyRefocus) { d.applyRefocus(); }
  }

  function btn(text, handler) {
    var b = document.createElement('button');
    b.type = 'button';
    b.className = 'btn btn-sm btn-ghost';
    b.textContent = text;
    b.addEventListener('click', handler);
    return b;
  }

  function shareURL(token) {
    return window.location.origin + '/s/' + token;
  }

  function copyLink(s) {
    var url = shareURL(s.token);
    // 复制唯一实现（v2/copy.js）：含「不支持 / 被拒」分支。
    if (window.v2copy) {
      window.v2copy.text(url, { okMsg: s.hasPassword ? '链接已复制（需口令）' : '链接已复制' });
      return;
    }
    if (window.v2toast) { window.v2toast('warn', url); }
  }

  function revoke(s) {
    // 登记「重渲染后焦点回列表」（动作会让列表整体重渲染）。
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.markRefocus) { d.markRefocus('#v2-sh-body'); }
    if (!window.v2confirm) { return; }
    window.v2confirm({
      title: '撤销分享？',
      message: '分享 ' + (s.filename || s.token) + ' 撤销后链接立即失效。',
      okText: '撤销', danger: true
    }, function () {
      // **返回 Promise**：`v2confirm` 据此保持对话框打开、禁用 Ok（防重复撤销）。
      return api.json('DELETE', '/api/shares/' + encodeURIComponent(s.token))
        .then(function () {
          if (window.v2toast) { window.v2toast('ok', '已撤销'); }
          load();
        })
        .catch(function (e) { banner(errText(e, '撤销'), 'warn', errTech(e)); });
    });
  }

  var all = [];

  // sharesNotice 是纯函数：列表被 `limit` 截断时给出提示（否则空串）。
  //
  // 两个必须说清的事实：
  //   1. 只返回了**最近一批**（更早的没列出来）；
  //   2. 分区顶部的状态筛选是**客户端过滤** ⇒ 它只作用于已加载的条目。
  // 不说的话，用户会以为「筛选出 3 条 = 只有 3 条」（与本仓「假全选」同一类缺陷）。
  function T(k) {
    var root = (typeof window !== 'undefined') ? window : null;
    return (root && root.v2i18n && root.v2i18n.t) ? root.v2i18n.t(k) : k;
  }

  function sharesNotice(body) {
    return body && body.truncated === true
      ? '仅显示最近一批分享链接（更早的未列出；筛选作用于已加载的条目）'
      : '';
  }

  function load() {
    if (!api) { return Promise.resolve(); }
    banner('');
    // 首帧/重载时别让「暂无分享链接」冒充加载结果（2026-12-11 实测：慢网络下先闪「暂无…」）。
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.loadingState) { d.loadingState('v2-sh-body', 'v2-sh-empty', 6); }
    var tok = latestToken('shares');
    return api.json('GET', '/api/shares')
      .then(function (body) {
             if (tok.stale()) { return; }
        all = normalizeShares(body);
        render(all);
        var notice = sharesNotice(body);
        if (notice) { banner(T? T(notice) : notice); }
      })
      .catch(function (e) {
        all = [];
        render(all);
        // 失败 ≠ 没有分享：隐藏空态（否则「读取失败」与「暂无分享链接」两个矛盾结论并存）。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-sh-empty').unknown(); }
        banner(errText(e, '分享列表加载'), 'warn', errTech(e));
      });
  }

  var inited = false;

  function init() {
    if (inited) { load(); return; }
    inited = true;
    var r = el('v2-sh-refresh'); if (r) { r.addEventListener('click', load); }
    var f = el('v2-sh-state'); if (f) { f.addEventListener('change', function () { render(all); }); }
    if (el('v2-sh-body')) { load(); }
  }

  if (typeof window !== 'undefined') { window.v2shares = { init: init, load: load }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { normalizeShares: normalizeShares, statusOf: statusOf, matches: matches, sharesNotice: sharesNotice };
  }
})();
