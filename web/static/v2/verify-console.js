// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台巡检分区：POST /api/verify 触发全仓 checksum 巡检并展示报告。
// 服务端在 busy 时返回 concurrent=true（不排队、不堆叠）；坏文件只隔离不删除。
'use strict';

(function () {

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  var api = typeof window === 'undefined' ? null : window.v2api;
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 状态横幅：渲染实现统一在 v2/banner.js（`window.v2banner.show`）。 */
  function banner(text, kind, tech) {
    if (window.v2banner) { window.v2banner.show(el('v2-vf-state'), text, { kind: kind, tech: tech }); return; }
    var box = el('v2-vf-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function normalizeReport(body) {
    var r = body || {};
    var arr = function (v) { return Array.isArray(v) ? v : []; };
    return {
      total: Number(r.total) || 0,
      ok: Number(r.ok) || 0,
      mismatched: arr(r.mismatched),
      missing: arr(r.missing),
      errors: arr(r.errors),
      skipped: Number(r.skipped) || 0,
      concurrent: !!r.concurrent
    };
  }

  function stat(label, value, cls) {
    var box = document.createElement('div');
    box.className = 'kpi' + (cls ? ' ' + cls : '');
    var k = document.createElement('div'); k.className = 'k'; k.textContent = label;
    var v = document.createElement('div'); v.className = 'v num'; v.textContent = String(value);
    box.appendChild(k); box.appendChild(v);
    return box;
  }

  // isSkippedReport 是纯函数：busy 时服务端返回 `concurrent:true` 的**空报告**。
  //
  // 为什么必须单列（2026-12-04）：空报告与「巡检完成、0 个核对项、全部一致」在数据上
  // 完全同形（total/ok/mismatched 全 0/空）⇒ 直接照常渲染会显示「0 个核对项 · 一切正常」，
  // **而本次巡检根本没跑**（这正是「空 ≠ 干净」的典型）。
  function isSkippedReport(rep) {
    return !!(rep && rep.concurrent === true);
  }

  function render(rep) {
    var kpis = el('v2-vf-kpis');
    if (!kpis) { return; }
    // 有报告 ⇒ 隐藏「尚未运行巡检」空态。
    var emptyBox = el('v2-vf-empty');
    if (emptyBox) { emptyBox.hidden = true; }
    var detail0 = el('v2-vf-detail');
    if (isSkippedReport(rep)) {
      // 本次被跳过：**不得**渲染全 0 的 KPI（那会被读成「巡检通过」）。
      kpis.textContent = '';
      kpis.hidden = true;
      if (detail0) { detail0.textContent = ''; detail0.hidden = true; }
      banner('已有巡检在进行中，本次请求被跳过——请稍后重试。', 'warn');
      return;
    }
    kpis.hidden = false;
    kpis.textContent = '';
    kpis.appendChild(stat('核对项', rep.total));
    kpis.appendChild(stat('一致', rep.ok));
    kpis.appendChild(stat('不符（已隔离）', rep.mismatched.length, rep.mismatched.length ? 'bad' : ''));
    kpis.appendChild(stat('缺失', rep.missing.length, rep.missing.length ? 'bad' : ''));
    kpis.appendChild(stat('读/隔离失败', rep.errors.length, rep.errors.length ? 'bad' : ''));
    kpis.appendChild(stat('跳过租户', rep.skipped));

    var detail = el('v2-vf-detail');
    if (detail) {
      detail.textContent = '';
      var rows = [];
      rep.mismatched.forEach(function (m) {
        rows.push(['不符', (m && m.path) || JSON.stringify(m)]);
      });
      rep.missing.forEach(function (p) { rows.push(['缺失', p]); });
      rep.errors.forEach(function (p) { rows.push(['错误', p]); });
      rows.forEach(function (kv) {
        var row = document.createElement('div');
        row.className = 'ver-row';
        var tag = document.createElement('span');
        tag.className = 'pill ' + (kv[0] === '错误' ? 'pill-warn' : 'pill-bad');
        tag.textContent = kv[0];
        var path = document.createElement('span');
        path.className = 'mono'; path.textContent = kv[1];
        row.appendChild(tag); row.appendChild(path);
        detail.appendChild(row);
      });
      detail.hidden = rows.length === 0;
    }

  }

  /** 播报出口（唯一实现在 v2dom.announce）。 */
  function announce(text) {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.announce) { d.announce(text); }
  }

  function run() {
    banner('');
    var vol = ((el('v2-vf-volume') || {}).value || '').trim();
    var body = new TextEncoder().encode(JSON.stringify({ volume: vol, force: true }));
    var btn = el('v2-vf-run');
    if (btn) {
      btn.disabled = true;
      btn.textContent = '巡检中…';
      // 巡检会重算每个台账文件的 SHA-256（大卷数分钟），读屏需要知道「正在忙」。
      btn.setAttribute('aria-busy', 'true');
    }
    api.json('POST', '/api/verify', { body: body, contentType: 'application/json' })
      .then(function (resp) {
        var rep = normalizeReport(resp);
        render(rep);
        // 结果是**整块替换**（KPI + 明细）：焦点与文档都没变 ⇒ 不播报的话读屏用户不知道跑完了。
        // 被跳过（并发中）时**不说「完成」**：那是另一份空报告，说完成等于撒谎。
        // 文案用**整句模板 + 命名占位符**（不拼接）：中英语序不同，拼接会在英文模式留下中文碎片。
        var I = (typeof window !== 'undefined') ? window.v2i18n : null;
        var say = function (tpl, params) { announce((I && I.tp) ? I.tp(tpl, params) : tpl); };
        if (isSkippedReport(rep)) {
          say('巡检被跳过：已有一次巡检在进行中');
        } else if (rep.skipped) {
          say('巡检完成：核对 {{n}} 项，一致 {{ok}}，不符 {{bad}}，缺失 {{miss}}，跳过租户 {{skip}}',
            { n: rep.total, ok: rep.ok, bad: rep.mismatched.length, miss: rep.missing.length, skip: rep.skipped });
        } else {
          say('巡检完成：核对 {{n}} 项，一致 {{ok}}，不符 {{bad}}，缺失 {{miss}}',
            { n: rep.total, ok: rep.ok, bad: rep.mismatched.length, miss: rep.missing.length });
        }
      })
      .catch(function (e) { banner(errText(e, '巡检'), 'warn', errTech(e)); })
      .then(function () {
        if (btn) { btn.disabled = false; btn.textContent = '开始巡检'; btn.removeAttribute('aria-busy'); }
      });
  }

  var inited = false;

  function init() {
    if (inited) { return; }
    inited = true;
    var btn = el('v2-vf-run'); if (btn) { btn.addEventListener('click', run); }
    var kpis = el('v2-vf-kpis');
    if (kpis && !kpis.children.length) { kpis.appendChild(stat('核对项', '—')); }
    // 空态：无 `report` 时给出「尚未运行」而不是**一片空白**（此前 rows=0 + 无 banner ⇒
    // 用户分不清「没数据 / 没开始 / 没权限」）。
    var empty = el('v2-vf-empty');
    if (empty) { empty.hidden = false; }
  }

  if (typeof window !== 'undefined') { window.v2verify = { init: init, run: run }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { isSkippedReport: isSkippedReport, normalizeReport: normalizeReport };
  }
})();
