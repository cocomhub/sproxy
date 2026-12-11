// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台接入分区：凭据清单（GET /api/credentials，admin）+ 接入指引。
// 非管理员/无凭据场景服务端回 403 ⇒ 只展示指引与降级提示，不伪造数据。
'use strict';

(function () {
  var api = typeof window === 'undefined' ? null : window.v2api;

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err），此处只做别名。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 状态横幅：渲染实现统一在 v2/banner.js。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  function banner(text, kind, tech) {
    if (window.v2banner) { window.v2banner.show(el('v2-ac-state'), text, { kind: kind, tech: tech }); return; }
    var box = el('v2-ac-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function normalizeAKs(body) {
    var list = body && Array.isArray(body.ak) ? body.ak : [];
    return list.filter(Boolean).map(function (k) {
      return {
        ak: k.ak || '', owner: k.owner || '',
        skCount: Number(k.sk_count) || 0, aliveSK: Number(k.alive_sk) || 0
      };
    });
  }

  function render(aks) {
    var tbody = el('v2-ac-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    aks.forEach(function (k) {
      var tr = document.createElement('tr');
      var cells = [k.ak, k.owner, String(k.skCount), String(k.aliveSK)];
      cells.forEach(function (v, i) {
        var td = document.createElement('td');
        td.textContent = v || '—';
        if (i === 0) { td.className = 'mono'; }
        if (i >= 2) { td.className = 'num r'; }
        tr.appendChild(td);
      });
      tbody.appendChild(tr);
    });
    var empty = el('v2-ac-empty');
    if (empty) { ((typeof window !== 'undefined' && window.v2dom) ? window.v2dom.emptyGate('v2-ac-empty') : { rows: function (n) { empty.hidden = n > 0; } }).rows(aks.length); }
  }

  function renderGuide() {
    var box = el('v2-ac-guide');
    if (!box) { return; }
    var origin = window.location.origin;
    var lines = [
      ['sclient', 'sclient --server ' + origin + ' list'],
      ['上传', 'sclient --server ' + origin + ' upload ./file.mp4'],
      ['隧道', 'sclient --server ' + origin + ' tunnel https://127.0.0.1:8080/'],
      ['WebDAV', origin + '/dav/', '（服务端 webdav.enabled=true 时可用）'],
      ['S3', origin + '/s3/', '（服务端 s3 启用时可用，SigV4 凭据在服务端配置）']
    ];
    box.textContent = '';
    lines.forEach(function (kv) {
      var row = document.createElement('div');
      row.className = 'kv';
      var k = document.createElement('span'); k.className = 'k muted'; k.textContent = kv[0];
      var v = document.createElement('code'); v.textContent = kv[1];
      row.appendChild(k); row.appendChild(v);
      // 说明单独成节点：URL 本身不翻译，但说明要能被词典命中
      // （拼在一串里 `origin + '（中文）'` 永远查不到词条 ⇒ 英文模式残留中文）。
      if (kv[2]) {
        var note = document.createElement('span');
        note.className = 'muted';
        note.textContent = kv[2];
        row.appendChild(note);
      }
      box.appendChild(row);
    });
  }

  function load() {
    banner('');
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.loadingState) { d.loadingState('v2-ac-body', 'v2-ac-empty', 4); }
    var tok = latestToken('access');
    api.json('GET', '/api/credentials')
      .then(function (body) {
      if (tok.stale()) { return; }
        var aks = normalizeAKs(body);
        render(aks);
        if (!aks.length) { banner('当前没有已登记凭据。'); }
      })
      .catch(function (e) {
        render([]);
        // 失败 ≠ 没有记录：隐藏空态，避免「读取失败 + 暂无数据」两个矛盾结论同时出现。
        if (typeof window !== 'undefined' && window.v2dom) { window.v2dom.emptyGate('v2-ac-empty').unknown(); }
        banner(errText(e, '凭据清单读取'), 'warn', errTech(e));
      });
  }

  var inited = false;

  function init() {
    if (inited) { return; }
    inited = true;
    var r = el('v2-ac-refresh'); if (r) { r.addEventListener('click', load); }
    renderGuide();
    if (el('v2-ac-body')) { load(); }
  }

  if (typeof window !== 'undefined') { window.v2access = { init: init, load: load }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { normalizeAKs: normalizeAKs };
  }
})();
