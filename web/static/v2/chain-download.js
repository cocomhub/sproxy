// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 链式下载：贴 N 个链接 → 建任务组 → 轮询组状态 → 全部完成后归档（全有或全无）。
// 编排在后端既有能力上（group + retry + archive require_all），本模块只管
// 「解析输入 / 建组 / 轮询 / 收尾动作」，关掉页面不影响服务端任务。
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


  /** 解析每行 `URL` 或 `URL<TAB>文件名`（与旧页/CLI 一致）；空行与 # 注释忽略。 */
  function parseLines(text) {
    var out = [];
    String(text == null ? '' : text).split(/\r?\n/).forEach(function (line) {
      var t = line.replace(/\s+$/, '');
      if (!t.trim() || t.trim().charAt(0) === '#') { return; }
      var parts = t.split('\t');
      var url = (parts[0] || '').trim();
      if (!url) { return; }
      out.push({ url: url, filename: (parts[1] || '').trim() });
    });
    return out;
  }

  /** 组进度摘要（completed/total + 是否可归档）。 */
  function groupProgress(g) {
    var total = Number(g && g.total_tasks) || 0;
    var done = Number(g && g.completed) || 0;
    var failed = Number(g && g.failed) || 0;
    var pct = total ? Math.round(done / total * 100) : 0;
    return { total: total, done: done, failed: failed, pct: pct, ready: total > 0 && done === total };
  }

  /** 归档名默认值：chain-<yyyymmdd-hhmmss>.tar.gz。 */
  function defaultArchiveName(now) {
    var d = now || new Date();
    var p = function (n) { return String(n).padStart(2, '0'); };
    return 'chain-' + d.getFullYear() + p(d.getMonth() + 1) + p(d.getDate()) + '-' +
      p(d.getHours()) + p(d.getMinutes()) + p(d.getSeconds()) + '.tar.gz';
  }

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { parseLines: parseLines, groupProgress: groupProgress, defaultArchiveName: defaultArchiveName };
  }
  if (typeof window === 'undefined') { return; }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  // toast：唯一实现 `v2/toast.js`（`window.v2toast`）；未装配时静默放行（不伪造结果）。
  var toast = (typeof window !== 'undefined' && window.v2toast) ? window.v2toast : function () {};

  /**
   * inflightGuard 写操作在途保护（唯一实现 `v2/inflight.js`）。
   *
   * 为什么需要（2026-12-07，人工使用体验）：「创建」是**创建实体**的写操作 —— 点确定后到对话框
   * 关闭之间没有反馈 ⇒ 慢网络下连点会**建出多个下载组**（每组都真的开始下载，白占带宽与配额，
   * 用户还得逐个删）。
   */
  // 透传 opts（默认 label「创建中…」；调用方可覆盖，不能把参数吃掉）。
  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  function openDialog() {
    var d = el('v2-chain-backdrop');
    if (!d) { return; }
    d.hidden = false;
    var a = el('v2-chain-archive');
    if (a && !a.value) { a.placeholder = defaultArchiveName(); }
    var u = el('v2-chain-urls');
    if (u) { u.focus(); }
  }

  function closeDialog() {
    var d = el('v2-chain-backdrop');
    if (d) { d.hidden = true; }
  }

  function submit() {
    var rows = parseLines((el('v2-chain-urls') || {}).value || '');
    if (!rows.length) { toast('warn', '至少一个下载链接'); return; }
    var name = 'chain-' + Date.now();
    // 服务端 urls 是对象数组（cloudfilename.Entry{url, filename}）；空 filename 表示自动命名。
    var body = { name: name, urls: rows.map(function (r) { return { url: r.url, filename: r.filename || '' }; }) };
    var vol = ((el('v2-chain-volume') || {}).value || '').trim();
    if (vol) { body.transfer = { volume: vol, path: '' }; }
    var archiveName = ((el('v2-chain-archive') || {}).value || '').trim() || defaultArchiveName();
    var autoArchive = !!(el('v2-chain-autoarchive') || {}).checked;
    return api.json('POST', '/api/cloud/groups', {
      body: new TextEncoder().encode(JSON.stringify(body)), contentType: 'application/json'
    }).then(function (res) {
      closeDialog();
      var gid = (res && (res.id || res.group_id)) || '';
      toast('ok', '已创建链式下载组：' + name);
      if (window.v2chainRun) { window.v2chainRun({ groupID: gid, archiveName: archiveName, autoArchive: autoArchive }); }
      var ta = el('v2-chain-urls'); if (ta) { ta.value = ''; }
    }).catch(function (e) { toast('bad', errText(e, '创建'), errTech(e)); });
  }

  var inited = false;
  function init() {
    if (inited) { return; }
    inited = true;
    var o = el('v2-chain-open'); if (o) { o.addEventListener('click', openDialog); }
    var c = el('v2-chain-cancel'); if (c) { c.addEventListener('click', closeDialog); }
    var k = el('v2-chain-ok');
    // 创建类按钮：在途禁用 + 「创建中…」文案（否则连点会建出多个下载组）。
    if (k) { k.addEventListener('click', inflightGuard(k, submit, { label: '创建中…' })); }
    var back = el('v2-chain-backdrop');
    if (back) { back.addEventListener('click', function (e) { if (e.target === back) { closeDialog(); } }); }
    // Esc 关闭（此前**完全没有**键盘关闭路径：另两个对话框都有，只有它漏了）。
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape') { return; }
      var b = el('v2-chain-backdrop');
      if (b && !b.hidden) { closeDialog(); }
    });
  }

  window.v2chain = { init: init, open: openDialog, close: closeDialog, submit: submit,
    parseLines: parseLines, groupProgress: groupProgress, defaultArchiveName: defaultArchiveName };
  if (document.readyState === 'loading') { document.addEventListener('DOMContentLoaded', init); }
  init();
})();
