// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 上传记录可观测视图：把 action=upload 审计事件渲染为汇总卡、收敛筛选、上传专用列表
// 与行内展开详情（分层阶段瀑布 + MD5 收敛卡）。
// 纯函数（格式化/阶段层级/筛选/聚合/分段）导出供 node 单测；DOM 部分只在浏览器装配。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2auditUpload = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {

  // 阶段受控枚举的中文标签与样式类（服务端 pkg/sync.Phase*；未知阶段原样显示）。
  var PHASE_META = {
    ingest: { label: '内容到达', cls: 'au-ph-ingest' },
    merge: { label: '分块合并', cls: 'au-ph-merge' },
    route: { label: '路由预检', cls: 'au-ph-route' },
    write: { label: '写入内核', cls: 'au-ph-write' },
    encrypt: { label: '加密', cls: 'au-ph-encrypt' },
    remote_upload: { label: '远端上传', cls: 'au-ph-remote_upload' },
    verify: { label: '写后校验', cls: 'au-ph-verify' },
    commit: { label: '提交收尾', cls: 'au-ph-commit' }
  };
  var WRITE_CHILDREN = ['encrypt', 'remote_upload', 'verify'];
  var TOP_ORDER = ['ingest', 'merge', 'route', 'write', 'commit'];

  function w() {
    return (typeof window !== 'undefined' && window) ? window : null;
  }

  function tr(tpl, params) {
    var win = w();
    if (win && win.v2i18n && win.v2i18n.tp) {
      return win.v2i18n.tp(tpl, params);
    }
    if (!params) { return tpl; }
    return String(tpl).replace(/\{\{(\w+)\}\}/g, function (_, k) {
      return params[k] == null ? '' : params[k];
    });
  }

  function fmtDur(ms) {
    if (ms == null || isNaN(Number(ms)) || Number(ms) < 0) { return '—'; }
    ms = Number(ms);
    if (ms === 0) { return '0ms'; }
    if (ms < 1000) { return Math.round(ms) + 'ms'; }
    if (ms < 60000) { return (ms / 1000).toFixed(2) + 's'; }
    var m = Math.floor(ms / 60000);
    var s = ((ms % 60000) / 1000).toFixed(1);
    return m + 'm ' + s + 's';
  }

  function fmtAxis(ms) {
    ms = Number(ms) || 0;
    if (ms < 1000) { return Math.round(ms) + 'ms'; }
    if (ms < 60000) { return (ms / 1000).toFixed(1) + 's'; }
    return (ms / 60000).toFixed(1) + 'm';
  }

  function fmtBytes(n) {
    n = Number(n);
    if (!n || n <= 0) { return '—'; }
    if (n < 1024) { return Math.round(n) + ' B'; }
    if (n < 1048576) { return (n / 1024).toFixed(n < 10240 ? 1 : 0) + ' KiB'; }
    if (n < 1073741824) { return (n / 1048576).toFixed(n < 104857600 ? 1 : 0) + ' MiB'; }
    return (n / 1073741824).toFixed(2) + ' GiB';
  }

  function fmtRate(bps) {
    bps = Number(bps);
    if (!bps || bps <= 0) { return ''; }
    if (bps < 1024) { return Math.round(bps) + ' B/s'; }
    if (bps < 1048576) { return (bps / 1024).toFixed(1) + ' KiB/s'; }
    return (bps / 1048576).toFixed(2) + ' MiB/s';
  }

  function effectiveVolume(ev) {
    if (!ev) { return ''; }
    if (ev.volume) { return String(ev.volume); }
    var detail = String(ev.detail || '');
    var parts = detail.split(/\s+/);
    for (var i = 0; i < parts.length; i++) {
      if (parts[i].indexOf('volume=') === 0) {
        return parts[i].slice('volume='.length);
      }
    }
    return '';
  }

  function uploadTrace(ev) {
    if (!ev || !ev.meta || typeof ev.meta !== 'object') { return null; }
    var t = ev.meta.upload_trace;
    if (!t || typeof t !== 'object') { return null; }
    return t;
  }

  function blobCounts(md5) {
    var m = md5 || {};
    var total = Number(m.total_blobs) || 0;
    var conv = Number(m.converged_blobs) || 0;
    var pending = Number(m.pending_blobs) || 0;
    return { total: total, conv: conv, pending: pending, hasBlob: total > 0 };
  }

  function md5Kind(md5) {
    if (!md5 || typeof md5 !== 'object') { return 'legacy'; }
    if (md5.status === 'pending' || (Number(md5.pending_blobs) || 0) > 0) { return 'pending'; }
    if (md5.first_pass_converged === true) { return 'first'; }
    if (md5.status === 'converged' || (Number(md5.converged_files) || 0) > 0) { return 'converged'; }
    return 'pending';
  }

  function eventKind(ev) {
    var t = uploadTrace(ev);
    if (!t) { return 'legacy'; }
    return md5Kind(t.md5);
  }

  function topPhases(trace) {
    var phases = (trace && Array.isArray(trace.phases)) ? trace.phases : [];
    var names = phases.map(function (p) { return p && p.name; });
    var hasWrite = names.indexOf('write') >= 0;
    return phases.filter(function (p) {
      if (!p || !p.name) { return false; }
      if (hasWrite && WRITE_CHILDREN.indexOf(p.name) >= 0) { return false; }
      return true;
    }).sort(function (a, b) {
      var sa = Number(a.start_ms) || 0, sb = Number(b.start_ms) || 0;
      if (sa !== sb) { return sa - sb; }
      var ia = TOP_ORDER.indexOf(a.name), ib = TOP_ORDER.indexOf(b.name);
      return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
    });
  }

  function waterfallRows(trace) {
    var phases = (trace && Array.isArray(trace.phases)) ? trace.phases : [];
    var present = {};
    phases.forEach(function (p) { if (p && p.name) { present[p.name] = p; } });
    var rows = [];
    function emit(p, child) {
      if (!p || !p.name) { return; }
      rows.push({
        name: p.name,
        child: !!child,
        start_ms: Number(p.start_ms) || 0,
        dur_ms: Number(p.dur_ms) || 0,
        bytes: Number(p.bytes) || 0
      });
    }
    topPhases(trace).forEach(function (p) {
      emit(p, false);
      if (p.name !== 'write') { return; }
      phases.filter(function (c) {
        return c && WRITE_CHILDREN.indexOf(c.name) >= 0;
      }).sort(function (a, b) {
        return (Number(a.start_ms) || 0) - (Number(b.start_ms) || 0);
      }).forEach(function (c) { emit(c, true); });
    });
    return rows;
  }

  function miniSegments(trace) {
    var total = Number(trace && trace.total_ms) || 0;
    if (total <= 0) { return []; }
    var out = [];
    topPhases(trace).forEach(function (p) {
      var dur = Number(p.dur_ms) || 0;
      if (dur <= 0) { return; }
      var meta = PHASE_META[p.name] || { cls: 'au-ph-commit' };
      var left = Math.max(0, Math.min(100, (Number(p.start_ms) || 0) / total * 100));
      var width = Math.max(0.8, Math.min(100 - left, dur / total * 100));
      out.push({
        name: p.name,
        cls: meta.cls,
        left: Math.round(left * 100) / 100,
        width: Math.round(width * 100) / 100,
        dur_ms: dur
      });
    });
    return out;
  }

  function blobSegments(converged, total, cap) {
    var t = Math.max(0, Math.floor(Number(total) || 0));
    var c = Math.max(0, Math.min(t, Math.floor(Number(converged) || 0)));
    if (t === 0) { return []; }
    var n = Math.min(t, Math.max(1, Math.floor(Number(cap) || 12)));
    var out = [];
    var ok = Math.round(c / t * n);
    for (var i = 0; i < n; i++) { out.push(i < ok); }
    return out;
  }

  function matchQuery(ev, q) {
    var needle = String(q == null ? '' : q).trim().toLowerCase();
    if (!needle) { return true; }
    return ((ev && ev.object) || '').toLowerCase().indexOf(needle) >= 0 ||
      effectiveVolume(ev).toLowerCase().indexOf(needle) >= 0;
  }

  function filterUploadEvents(events, opts) {
    var o = opts || {};
    var kind = o.kind || 'all';
    var out = [];
    (Array.isArray(events) ? events : []).forEach(function (ev) {
      if (!ev) { return; }
      if (!matchQuery(ev, o.query)) { return; }
      var vol = effectiveVolume(ev);
      if (o.volume && vol !== String(o.volume)) { return; }
      var k = eventKind(ev);
      if (k === 'legacy') {
        if (o.showLegacy && kind === 'all') { out.push(ev); }
        return;
      }
      if (kind === 'all') { out.push(ev); return; }
      if (kind === 'converged' && (k === 'first' || k === 'converged')) { out.push(ev); return; }
      if (kind === 'first' && k === 'first') { out.push(ev); return; }
      if (kind === 'pending' && k === 'pending') { out.push(ev); return; }
    });
    return out;
  }

  function summarizeUploads(events) {
    var byFile = Object.create(null);
    (Array.isArray(events) ? events : []).forEach(function (ev) {
      if (!ev || ev.action !== 'upload' || ev.result !== 'success') { return; }
      var vol = effectiveVolume(ev);
      var key = String(ev.owner || '') + '\u0000' + vol + '\u0000' + String(ev.object || '');
      var rec = byFile[key];
      if (!rec) { rec = byFile[key] = { trace: null }; }
      var t = uploadTrace(ev);
      if (t) { rec.trace = t; }
    });
    var out = {
      total_files: 0, converged_files: 0, first_pass_converged_files: 0,
      pending_files: 0, total_blobs: 0, converged_blobs: 0, pending_blobs: 0, untracked_files: 0
    };
    Object.keys(byFile).forEach(function (key) {
      var rec = byFile[key];
      if (!rec.trace) { out.untracked_files++; return; }
      out.total_files++;
      var md5 = rec.trace.md5 || {};
      var kind = md5Kind(md5);
      if (kind === 'first') {
        out.converged_files++;
        out.first_pass_converged_files++;
      } else if (kind === 'converged') {
        out.converged_files++;
      } else {
        out.pending_files++;
      }
      out.total_blobs += Number(md5.total_blobs) || 0;
      out.converged_blobs += Number(md5.converged_blobs) || 0;
      out.pending_blobs += Number(md5.pending_blobs) || 0;
    });
    return out;
  }

  // ---------- DOM 渲染（仅浏览器调用） ----------

  var state = {
    kind: 'all', query: '', showLegacy: false, open: Object.create(null),
    events: [], summary: null, loaded: false, bound: false
  };

  function doc() { var win = w(); return win ? win.document : null; }
  function node(id) {
    var win = w();
    var d = win && win.v2dom;
    if (d && d.el) { return d.el(id); }
    var D = doc();
    return D ? D.getElementById(id) : null;
  }
  function mk(tag, cls, text) {
    var D = doc();
    var e = D.createElement(tag);
    if (cls) { e.className = cls; }
    if (text != null) { e.textContent = text; }
    return e;
  }
  function setText(id, text) {
    var e = node(id);
    if (e) { e.textContent = text == null ? '' : String(text); }
  }
  function clear(e) { while (e && e.firstChild) { e.removeChild(e.firstChild); } }

  function timeText(ts) {
    var t = Date.parse(ts || '');
    if (isNaN(t)) { return '—'; }
    var win = w();
    if (win && win.sharedFormat && win.sharedFormat.formatTime) {
      return win.sharedFormat.formatTime(t);
    }
    var D = new Date(t);
    return D.toLocaleString();
  }

  function phaseLabel(name) {
    var meta = PHASE_META[name];
    return tr(meta ? meta.label : String(name));
  }
  function phaseClass(name) {
    var meta = PHASE_META[name];
    return meta ? meta.cls : 'au-ph-commit';
  }

  function kpiSummary() {
    var s = state.summary || {};
    var total = Number(s.total_files) || 0;
    var conv = Number(s.converged_files) || 0;
    var first = Number(s.first_pass_converged_files) || 0;
    var pending = Number(s.pending_files) || 0;
    var untracked = Number(s.untracked_files) || 0;
    var b = blobCounts(s);

    setText('v2-au-kpi-total', total);
    setText('v2-au-kpi-total-sub', untracked > 0
      ? tr('旧记录 {{n}} 条未计入（无 trace）', { n: untracked })
      : tr('全部记录均带 trace'));
    setText('v2-au-kpi-converged', conv);
    setText('v2-au-kpi-converged-den', tr('/ {{n}} 文件', { n: total }));
    setText('v2-au-kpi-converged-sub', tr('其中首次上传即收敛 {{n}}', { n: first }));
    setText('v2-au-kpi-pending', pending);
    setText('v2-au-kpi-pending-sub', b.pending > 0
      ? tr('{{n}} 个 blob 等待后台复查', { n: b.pending })
      : tr('无待收敛 blob'));
    setText('v2-au-kpi-blobs', b.hasBlob ? b.conv : '—');
    setText('v2-au-kpi-blobs-den', b.hasBlob ? tr('/ {{n}}', { n: b.total }) : '');
    setText('v2-au-kpi-blobs-sub', b.pending > 0
      ? tr('待收敛 {{n}}', { n: b.pending })
      : (b.hasBlob ? tr('全部 blob 已收敛') : tr('无数据分块（文件级校验）')));

    var bar = node('v2-au-kpi-blobbar');
    if (bar) {
      clear(bar);
      bar.setAttribute('aria-hidden', 'true');
      blobSegments(b.conv, b.total, 16).forEach(function (ok) {
        var seg = mk('span', 'au-blob-mini-seg ' + (ok ? 'au-blob-mini-ok' : 'au-blob-mini-miss'));
        bar.appendChild(seg);
      });
    }
  }

  function md5Pill(kind) {
    if (kind === 'first') { return mk('span', 'pill pill-ok', tr('首次即收敛')); }
    if (kind === 'converged') { return mk('span', 'pill pill-ok', tr('已收敛')); }
    if (kind === 'pending') { return mk('span', 'pill pill-warn', tr('待收敛')); }
    return mk('span', 'pill pill-mute', tr('旧记录'));
  }

  function md5SubText(ev) {
    var t = uploadTrace(ev);
    if (!t) { return tr('无 trace'); }
    var b = blobCounts(t.md5);
    if (!b.hasBlob) { return tr('无数据分块'); }
    if (b.pending > 0) {
      return tr('blob {{conv}}/{{total}} · 待 {{pending}}', { conv: b.conv, total: b.total, pending: b.pending });
    }
    return tr('blob {{conv}}/{{total}}', { conv: b.conv, total: b.total });
  }

  function miniBarInto(cell, trace) {
    var track = mk('div', 'au-mini-track');
    track.setAttribute('aria-hidden', 'true');
    var legend = [];
    miniSegments(trace).forEach(function (seg) {
      var bar = mk('span', 'au-mini-seg ' + seg.cls);
      bar.style.left = seg.left + '%';
      bar.style.width = seg.width + '%';
      bar.title = phaseLabel(seg.name) + ' ' + fmtDur(seg.dur_ms);
      track.appendChild(bar);
      legend.push(phaseLabel(seg.name) + ' ' + fmtDur(seg.dur_ms));
    });
    cell.appendChild(track);
    cell.appendChild(mk('div', 'au-mini-legend', legend.join(' · ')));
  }

  function rowKey(ev, idx) {
    return 'u' + String(idx);
  }

  function detailRow(ev, key) {
    var trEl = mk('tr', 'au-detail-row');
    var td = mk('td');
    td.colSpan = 7;
    var t = uploadTrace(ev);
    if (!t) {
      var inner = mk('div', 'au-detail-inner');
      var top = mk('div', 'au-detail-top');
      var title = mk('div', 'au-detail-title');
      title.appendChild(mk('b', '', tr('旧版上传记录')));
      title.appendChild(mk('span', 'pill pill-mute', tr('无 trace')));
      top.appendChild(title);
      inner.appendChild(top);
      inner.appendChild(mk('div', 'au-wf-foot', tr('该记录产生于 upload_trace 上线之前，没有阶段与 MD5 收敛数据；不计入可观测上传统计。')));
      td.appendChild(inner);
      trEl.appendChild(td);
      return trEl;
    }
    var wrap = mk('div', 'au-detail-inner');
    var head = mk('div', 'au-detail-top');
    var headTitle = mk('div', 'au-detail-title');
    headTitle.appendChild(mk('b', '', tr('阶段耗时')));
    headTitle.appendChild(mk('span', 'au-note-tag', tr('write 为宽阶段，包含加密 / 远传 / 校验子阶段')));
    headTitle.appendChild(mk('span', 'au-note-tag', tr('总耗时 {{ms}} · 不累加阶段', { ms: fmtDur(t.total_ms) })));
    head.appendChild(headTitle);
    var copyBtn = mk('button', 'au-link-btn', tr('复制 JSON'));
    copyBtn.type = 'button';
    copyBtn.setAttribute('data-au-copy', key);
    copyBtn.setAttribute('aria-label', tr('复制 {{name}} 的上传 trace JSON', { name: ev.object || '' }));
    head.appendChild(copyBtn);
    wrap.appendChild(head);

    var grid = mk('div', 'au-detail-grid');
    var panel = mk('div', 'au-panel');
    var pTitle = mk('div', 'au-panel-title');
    pTitle.appendChild(mk('span', '', tr('阶段瀑布')));
    pTitle.appendChild(mk('span', 'au-panel-sub', tr('0 → {{ms}}', { ms: fmtDur(t.total_ms) })));
    panel.appendChild(pTitle);

    var total = Number(t.total_ms) || 1;
    var axis = mk('div', 'au-wf-axis-row');
    axis.appendChild(mk('span', 'au-wf-head', tr('阶段')));
    var axisTrack = mk('div', 'au-wf-axis');
    [0, 0.25, 0.5, 0.75, 1].forEach(function (f, i) {
      var tick = mk('span', 'au-wf-tick' + (i === 0 ? ' au-wf-tick-first' : (i === 4 ? ' au-wf-tick-last' : '')), fmtAxis(total * f));
      tick.style.left = (f * 100) + '%';
      axisTrack.appendChild(tick);
    });
    axis.appendChild(axisTrack);
    axis.appendChild(mk('span', 'au-wf-head au-wf-head-r', tr('开始')));
    axis.appendChild(mk('span', 'au-wf-head au-wf-head-r', tr('耗时')));
    axis.appendChild(mk('span', 'au-wf-head au-wf-head-r', tr('字节')));
    panel.appendChild(axis);

    var rows = waterfallRows(t);
    if (!rows.length) {
      panel.appendChild(mk('div', 'au-wf-foot', tr('该记录没有阶段耗时数据。')));
    }
    rows.forEach(function (r) {
      var row = mk('div', 'au-wf-row');
      var label = mk('div', 'au-wf-label' + (r.child ? ' au-wf-label-child' : ''));
      label.title = r.name;
      label.appendChild(mk('span', '', phaseLabel(r.name)));
      label.appendChild(mk('code', '', r.name));
      row.appendChild(label);
      var track = mk('div', 'au-wf-track');
      var bar = mk('div', 'au-wf-bar ' + phaseClass(r.name));
      var left = Math.max(0, Math.min(100, r.start_ms / total * 100));
      var width = Math.max(0.6, Math.min(100 - left, r.dur_ms / total * 100));
      bar.style.left = left.toFixed(2) + '%';
      bar.style.width = width.toFixed(2) + '%';
      bar.title = phaseLabel(r.name) + ' ' + fmtDur(r.dur_ms);
      track.appendChild(bar);
      row.appendChild(track);
      row.appendChild(mk('div', 'au-wf-num', r.start_ms ? '+' + fmtDur(r.start_ms) : '0'));
      row.appendChild(mk('div', 'au-wf-num au-wf-dur', fmtDur(r.dur_ms)));
      row.appendChild(mk('div', 'au-wf-num', r.bytes ? fmtBytes(r.bytes) : '—'));
      panel.appendChild(row);
    });
    panel.appendChild(mk('div', 'au-wf-foot', tr('阶段可并发或嵌套（如 write 覆盖加密 → 远传 → 校验）；远端上传字节含封装/元数据开销。')));
    grid.appendChild(panel);

    grid.appendChild(md5Panel(t, ev));
    wrap.appendChild(grid);

    var meta = mk('div', 'au-detail-meta');
    function metaItem(label, value) {
      var span = mk('span', 'au-detail-meta-item');
      span.appendChild(mk('span', '', label + ' '));
      span.appendChild(mk('b', '', value));
      meta.appendChild(span);
    }
    metaItem(tr('操作时间'), timeText(ev.ts));
    metaItem(tr('主体'), ev.actor ? String(ev.actor).slice(0, 13) + '…' : '—');
    metaItem(tr('卷'), effectiveVolume(ev) || '—');
    metaItem(tr('模式'), t.mode || '—');
    metaItem(tr('结果'), ev.result === 'success' ? tr('成功') : (ev.result || '—'));
    wrap.appendChild(meta);

    var raw = mk('details', 'au-raw-json');
    raw.appendChild(mk('summary', '', tr('原始 JSON')));
    var payload = {
      event: { object: ev.object, volume: effectiveVolume(ev), ts: ev.ts, result: ev.result, step: ev.step || 'upload' },
      upload_trace: t
    };
    raw.appendChild(mk('pre', '', JSON.stringify(payload, null, 2)));
    wrap.appendChild(raw);

    td.appendChild(wrap);
    trEl.appendChild(td);
    return trEl;
  }

  function md5Panel(t, ev) {
    var md5 = t.md5 || {};
    var kind = md5Kind(md5);
    var b = blobCounts(md5);
    var panel = mk('div', 'au-md-panel');
    var head = mk('div', 'au-md-head');
    head.appendChild(mk('b', '', tr('MD5 收敛')));
    head.appendChild(md5Pill(kind === 'legacy' ? 'pending' : kind));
    panel.appendChild(head);

    var big = mk('div', 'au-md-big');
    if (b.hasBlob) {
      big.appendChild(mk('strong', 'au-md-big-num', String(b.conv)));
      big.appendChild(mk('span', 'au-md-big-unit', tr('/ {{total}} blob 已收敛', { total: b.total })));
    } else {
      big.appendChild(mk('strong', 'au-md-big-num', '—'));
      big.appendChild(mk('span', 'au-md-big-unit', tr('无数据分块（文件级校验）')));
    }
    panel.appendChild(big);

    if (b.hasBlob) {
      var bar = mk('div', 'au-blob-bar');
      bar.setAttribute('role', 'img');
      bar.setAttribute('aria-label', tr('blob 已收敛 {{conv}} / {{total}}，待收敛 {{pending}}', {
        conv: b.conv, total: b.total, pending: b.pending
      }));
      blobSegments(b.conv, b.total, 24).forEach(function (ok) {
        bar.appendChild(mk('span', 'au-blob-seg ' + (ok ? 'au-blob-ok' : 'au-blob-miss')));
      });
      panel.appendChild(bar);
    }

    var kv = mk('dl', 'au-md-kv');
    function kvItem(label, value, cls) {
      kv.appendChild(mk('dt', '', label));
      kv.appendChild(mk('dd', cls || '', value));
    }
    kvItem(tr('首次上传即收敛'), (kind === 'first' || md5.first_pass_converged === true) ? tr('是') : tr('否'),
      (kind === 'first' || md5.first_pass_converged === true) ? 'au-md-ok' : '');
    kvItem(tr('文件级'), String(Number(md5.converged_files) || 0) + ' / ' + String(Number(md5.total_files) || 1),
      (Number(md5.converged_files) || 0) >= (Number(md5.total_files) || 1) ? 'au-md-ok' : '');
    kvItem(tr('待收敛 blob'), b.hasBlob ? String(b.pending) : '—', b.pending > 0 ? 'au-md-warn' : '');
    kvItem(tr('判定范围'), tr('上传完成快照'));
    panel.appendChild(kv);

    var hint;
    if (kind === 'pending') {
      hint = mk('div', 'au-md-hint au-md-hint-warn');
      hint.appendChild(mk('span', '', tr('后台会自动复查并修复 {{n}} 个 blob；修复进度见 ', { n: b.pending }) + ' '));
      var link = mk('a', '', tr('问题中心 →'));
      link.href = '#/system/issues?q=blob_md5_unconverged';
      hint.appendChild(link);
    } else {
      hint = mk('div', 'au-md-hint au-md-hint-ok', tr('首次上传即收敛，无需后台复查。'));
    }
    panel.appendChild(hint);
    return panel;
  }

  function buildUploadRow(ev, idx) {
    var key = rowKey(ev, idx);
    var t = uploadTrace(ev);
    var kind = eventKind(ev);
    var isOpen = !!state.open[key];
    var trEl = mk('tr', 'au-row' + (t ? '' : ' au-legacy') + (isOpen ? ' au-row-open' : ''));
    trEl.setAttribute('data-au-id', key);

    var fileTd = mk('td', 'au-col-file');
    var name = mk('div', 'au-file-name', ev.object || '—');
    name.title = ev.object || '';
    if (t && t.mode) { name.appendChild(mk('span', 'au-mode-tag', t.mode)); }
    fileTd.appendChild(name);
    var sub = mk('div', 'au-file-sub');
    var vol = effectiveVolume(ev);
    if (vol) { sub.appendChild(mk('span', 'au-m-vol', vol + ' · ')); }
    var actor = ev.actor ? String(ev.actor).slice(0, 13) + '…' : '—';
    sub.appendChild(mk('span', '', timeText(ev.ts) + ' · ' + actor));
    fileTd.appendChild(sub);
    trEl.appendChild(fileTd);

    var volTd = mk('td', 'au-col-vol');
    var volChip = mk('span', 'au-vol-chip', vol || '—');
    volChip.title = vol || '';
    volTd.appendChild(volChip);
    trEl.appendChild(volTd);

    var sizeTd = mk('td', 'au-col-size r', t ? fmtBytes(ev.bytes || t.bytes) : '—');
    trEl.appendChild(sizeTd);

    var md5Td = mk('td', 'au-col-md5');
    md5Td.appendChild(md5Pill(kind));
    md5Td.appendChild(mk('div', 'au-md5-sub', md5SubText(ev)));
    trEl.appendChild(md5Td);

    var totalTd = mk('td', 'au-col-total r');
    totalTd.appendChild(mk('div', 'au-total-main', t ? fmtDur(t.total_ms) : '—'));
    if (t) { totalTd.appendChild(mk('div', 'au-total-sub', fmtRate(t.bw_bps))); }
    trEl.appendChild(totalTd);

    var traceTd = mk('td', 'au-col-trace');
    if (t) { miniBarInto(traceTd, t); } else { traceTd.appendChild(mk('span', 'muted fs-2xs', '—')); }
    trEl.appendChild(traceTd);

    var actTd = mk('td', 'au-col-act');
    var btn = mk('button', 'au-icon-btn');
    btn.type = 'button';
    btn.setAttribute('data-au-toggle', key);
    btn.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
    btn.setAttribute('aria-label', tr(isOpen ? '收起 {{name}} 详情' : '展开 {{name}} 详情', { name: ev.object || '' }));
    btn.title = tr(isOpen ? '收起详情' : '展开详情');
    btn.appendChild(mk('span', 'au-chev' + (isOpen ? ' au-chev-open' : ''), '▸'));
    actTd.appendChild(btn);
    trEl.appendChild(actTd);
    return trEl;
  }

  function renderList() {
    var tbody = node('v2-au-upload-body');
    if (!tbody) { return; }
    var events = state.events || [];
    var summary = state.summary || {};
    var q = state.query;
    var counts = { all: 0, converged: 0, first: 0, pending: 0 };
    events.forEach(function (ev) {
      if (!matchQuery(ev, q)) { return; }
      var k = eventKind(ev);
      if (k === 'legacy') { return; }
      counts.all++;
      if (k === 'first') { counts.first++; counts.converged++; }
      else if (k === 'converged') { counts.converged++; }
      else if (k === 'pending') { counts.pending++; }
    });
    var D = doc();
    if (D) {
      Array.prototype.forEach.call(D.querySelectorAll('.au-filter-chip'), function (chip) {
        var k = chip.getAttribute('data-au-kind') || 'all';
        chip.setAttribute('aria-pressed', state.kind === k ? 'true' : 'false');
        var c = chip.querySelector('.au-chip-count');
        if (c) { c.textContent = String(counts[k] == null ? 0 : counts[k]); }
      });
    }

    var loadedLegacy = events.filter(function (ev) { return eventKind(ev) === 'legacy'; }).length;
    var legacyTotal = Math.max(Number(summary.untracked_files) || 0, loadedLegacy);
    var toggle = node('v2-au-show-legacy');
    var toggleLabel = node('v2-au-legacy-toggle');
    var legacyCount = node('v2-au-legacy-count');
    if (toggle) { toggle.checked = !!state.showLegacy; }
    if (toggleLabel) { toggleLabel.hidden = legacyTotal <= 0; }
    if (legacyCount) { legacyCount.textContent = tr('（{{n}} 条 · 无阶段数据）', { n: legacyTotal }); }

    var legacyNote = node('v2-au-legacy-note');
    var legacyNoteText = node('v2-au-legacy-note-text');
    if (legacyNote) { legacyNote.hidden = state.showLegacy || legacyTotal <= 0; }
    if (legacyNoteText) {
      legacyNoteText.textContent = tr('另有 {{n}} 条旧版上传记录（无阶段 / 收敛数据，不计入汇总）', { n: legacyTotal });
    }

    var visible = filterUploadEvents(events, {
      kind: state.kind, query: state.query, showLegacy: state.showLegacy
    });
    clear(tbody);
    visible.forEach(function (ev) {
      var idx = events.indexOf(ev);
      if (idx < 0) { idx = 0; }
      var key = rowKey(ev, idx);
      tbody.appendChild(buildUploadRow(ev, idx));
      if (state.open[key]) { tbody.appendChild(detailRow(ev, key)); }
    });
    var empty = node('v2-au-upload-empty');
    if (empty) { empty.hidden = visible.length > 0; }
  }

  function render(body) {
    var events = (body && Array.isArray(body.events)) ? body.events.filter(function (e) { return e && e.ts; }) : [];
    var summary = body && body.upload_summary;
    if (!summary || typeof summary !== 'object') { summary = summarizeUploads(events); }
    state.events = events;
    state.summary = summary;
    state.loaded = true;
    state.open = Object.create(null);
    kpiSummary();
    renderList();
  }

  function showLoading() {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.loadingState) { d.loadingState('v2-au-upload-body', 'v2-au-upload-empty', 7); }
    var legacyNote = node('v2-au-legacy-note');
    if (legacyNote) { legacyNote.hidden = true; }
  }

  function renderError() {
    state.events = [];
    state.summary = null;
    state.loaded = false;
    var tbody = node('v2-au-upload-body');
    if (tbody) { clear(tbody); }
    var empty = node('v2-au-upload-empty');
    if (empty) { empty.hidden = true; }
    // 失败 ≠ 全 0：不得把汇总显示成 0 / 「全部已收敛」；占位回 — 并清空副文案。
    ['v2-au-kpi-total', 'v2-au-kpi-converged', 'v2-au-kpi-pending', 'v2-au-kpi-blobs'].forEach(function (id) {
      setText(id, '—');
    });
    ['v2-au-kpi-total-sub', 'v2-au-kpi-converged-den', 'v2-au-kpi-converged-sub',
      'v2-au-kpi-pending-sub', 'v2-au-kpi-blobs-den', 'v2-au-kpi-blobs-sub'].forEach(function (id) {
      setText(id, '');
    });
    var bar = node('v2-au-kpi-blobbar');
    if (bar) { clear(bar); }
  }

  function findEvent(key) {
    var D = doc();
    if (!D) { return null; }
    var row = D.querySelector('tr.au-row[data-au-id="' + String(key).replace(/"/g, '\\"') + '"]');
    if (!row) { return null; }
    var idx = parseInt(String(key).replace(/^u/, ''), 10);
    return (idx >= 0 && idx < state.events.length) ? { ev: state.events[idx], idx: idx } : null;
  }

  function copyEvent(key) {
    var f = findEvent(key);
    if (!f) { return; }
    var t = uploadTrace(f.ev);
    var payload = {
      event: { object: f.ev.object, volume: effectiveVolume(f.ev), ts: f.ev.ts, result: f.ev.result, step: f.ev.step || 'upload' },
      upload_trace: t
    };
    var win = w();
    var cp = win && win.v2copy;
    if (cp && cp.text) {
      cp.text(JSON.stringify(payload, null, 2), { okMsg: tr('已复制上传 trace JSON') });
    }
  }

  function bind() {
    if (state.bound) { return; }
    state.bound = true;
    var D = doc();
    if (!D) { return; }
    var q = node('v2-au-q');
    if (q) {
      q.addEventListener('input', function () {
        state.query = q.value || '';
        renderList();
      });
    }
    Array.prototype.forEach.call(D.querySelectorAll('.au-filter-chip'), function (chip) {
      chip.addEventListener('click', function () {
        state.kind = chip.getAttribute('data-au-kind') || 'all';
        renderList();
      });
    });
    var toggle = node('v2-au-show-legacy');
    if (toggle) {
      toggle.addEventListener('change', function () {
        state.showLegacy = !!toggle.checked;
        renderList();
      });
    }
    var link = node('v2-au-legacy-link');
    if (link) {
      link.addEventListener('click', function () {
        state.showLegacy = true;
        if (toggle) { toggle.checked = true; }
        renderList();
      });
    }
    var tbody = node('v2-au-upload-body');
    if (tbody) {
      tbody.addEventListener('click', function (e) {
        var target = e.target;
        if (!target || !target.closest) { return; }
        var copy = target.closest('[data-au-copy]');
        if (copy) {
          e.preventDefault();
          copyEvent(copy.getAttribute('data-au-copy'));
          return;
        }
        var btn = target.closest('[data-au-toggle]');
        if (btn) {
          var key = btn.getAttribute('data-au-toggle');
          if (state.open[key]) { delete state.open[key]; } else { state.open[key] = true; }
          renderList();
          var nb = tbody.querySelector('[data-au-toggle="' + key + '"]');
          if (nb && nb.focus) { try { nb.focus(); } catch (err) { /* ignore */ } }
          return;
        }
        var row = target.closest('tr.au-row');
        if (row && !target.closest('a, details, summary')) {
          var rk = row.getAttribute('data-au-id');
          if (!rk) { return; }
          if (state.open[rk]) { delete state.open[rk]; } else { state.open[rk] = true; }
          renderList();
        }
      });
    }
    var win = w();
    if (win && win.addEventListener) {
      win.addEventListener('v2:lang', function () {
        if (!state.loaded) { return; }
        kpiSummary();
        renderList();
      });
    }
  }

  function init() { bind(); }

  function resetLocal() {
    state.kind = 'all';
    state.query = '';
    state.showLegacy = false;
    state.open = Object.create(null);
    var q = node('v2-au-q');
    if (q) { q.value = ''; }
    var toggle = node('v2-au-show-legacy');
    if (toggle) { toggle.checked = false; }
  }

  function setQuery(v) {
    state.query = v || '';
    if (state.loaded) { renderList(); }
  }

  return {
    // pure
    PHASE_META: PHASE_META,
    fmtDur: fmtDur, fmtAxis: fmtAxis, fmtBytes: fmtBytes, fmtRate: fmtRate,
    effectiveVolume: effectiveVolume, uploadTrace: uploadTrace, md5Kind: md5Kind,
    blobCounts: blobCounts, md5SubText: md5SubText,
    eventKind: eventKind, topPhases: topPhases, waterfallRows: waterfallRows,
    miniSegments: miniSegments, blobSegments: blobSegments, filterUploadEvents: filterUploadEvents,
    summarizeUploads: summarizeUploads,
    // view
    init: init, render: render, showLoading: showLoading, renderError: renderError,
    resetLocal: resetLocal, setQuery: setQuery
  };
});
