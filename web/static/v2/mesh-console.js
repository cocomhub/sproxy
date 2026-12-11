// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台集群分区：Mesh 状态（GET /api/mesh/status）与 Hub 节点（GET /api/hub/nodes|stats）。
// Hub 未启用时服务端返回 403/404 ⇒ 分区展示明确的「未启用」而不是空白。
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

  /** 状态横幅：渲染实现统一在 v2/banner.js；本文件按元素 id 指定目标。 */
  function banner(id, text, kind, tech) {
    var box = el(id);
    if (window.v2banner) { window.v2banner.show(box, text, { kind: kind, tech: tech }); return; }
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function row(cells, cls) {
    var tr = document.createElement('tr');
    cells.forEach(function (v, i) {
      var td = document.createElement('td');
      td.textContent = v == null || v === '' ? '—' : String(v);
      if (i === 0) { td.className = 'mono'; }
      tr.appendChild(td);
    });
    if (cls) { tr.className = cls; }
    return tr;
  }

  function faceText(f) {
    if (!f) { return '未启用'; }
    return (f.enabled ? '启用' : '未启用') + (f.addr ? ' · ' + f.addr : '') + ' · pinned ' + (f.pinned || 0);
  }

  function renderMesh(st) {
    var tbody = el('v2-mesh-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    var s = st || {};
    tbody.appendChild(row(['remote_read', faceText(s.remote_read), s.remote_read && s.remote_read.enabled ? 'ok' : 'off']));
    tbody.appendChild(row(['remote_write', faceText(s.remote_write), s.remote_write && s.remote_write.enabled ? 'ok' : 'off']));
    if (s.node) {
      tbody.appendChild(row(['node', (s.node.running ? '运行中' : '未运行') + ' · ' + (s.node.node_id || '—'),
        (s.node.hub_url || '') + (s.node.webrtc ? ' · webrtc' : '')]));
    } else {
      tbody.appendChild(row(['node', '未配置', 'off']));
    }
    tbody.appendChild(row(['signaling', s.signaling_enabled ? '启用' : '未启用', s.hub_url || '—']));
    var empty = el('v2-mesh-empty');
    if (empty) { empty.hidden = true; }
  }

  function loadMesh() {
    if (!api) { return; }
    banner('v2-mesh-state', '');
    api.json('GET', '/api/mesh/status')
      .then(function (st) { renderMesh(st); })
      .catch(function (e) { banner('v2-mesh-state', errText(e, 'Mesh 状态读取'), 'warn', errTech(e)); });
  }

  // T 走 i18n 词典（无 v2i18n 时原样返回中文，便于 node 单测）。
  function T(k) { return (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.t) ? window.v2i18n.t(k) : k; }

  var hubAdmin = false;

  // qualityLabel 把服务端质量分档翻成**中文状态词**（v2 界面不展示英文机器值）。
  // healthy/degraded/stale/unknown 四个取值见 pkg/server/hubview 的 QualityFor；
  // 未知取值原样返回（不猜、不吞）。
  var QUALITY_LABELS = { healthy: '健康', degraded: '降级', stale: '陈旧', unknown: '未知' };
  function qualityLabel(q) {
    if (!q) { return '—'; }
    var zh = QUALITY_LABELS[q];
    if (!zh) { return String(q); }
    return T(zh);
  }

  function renderHub(nodes, stats) {
    var tbody = el('v2-hub-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    nodes.forEach(function (n) {
      var tr = row([
        n.id || n.node_id || '', (n.services || []).join(', ') || '—',
        qualityLabel(n.quality), rttLabel(n.rtt_ms),
        (n.virtual_ip || '—')
      ]);
      if (hubAdmin) {
        var act = document.createElement('td');
        act.className = 'r actions';
        var id = n.id || n.node_id || '';
        if (id) { act.appendChild(kickBtn(id)); }
        tr.appendChild(act);
      }
      tbody.appendChild(tr);
    });
    var empty = el('v2-hub-empty');
    if (empty) { empty.hidden = nodes.length > 0; }
    var stat = el('v2-hub-stats');
    if (stat) {
      stat.hidden = false;
      stat.textContent = '节点 ' + (stats.nodes != null ? stats.nodes : nodes.length) +
        ' · 在线 ' + (stats.online != null ? stats.online : '—') +
        ' · 转发 ' + (stats.relayed != null ? stats.relayed : '—');
    }
  }

  /**
   * rttLabel 统一 RTT 呈现（2026-12-11）：此前 `null` 显示「—」、负数显示「未采样」——
   * 同一含义（没有采样）两种写法，且「—」没有说明。现在统一「未采样」。
   */
  function rttLabel(v) {
    if (v == null || v < 0) { return '未采样'; }
    return v + ' ms';
  }

  /** 「踢出」按钮（仅 admin 渲染）：二次确认后 DELETE /api/hub/nodes/{id}。 */
  function kickBtn(id) {
    var b = document.createElement('button');
    b.type = 'button';
    b.className = 'btn btn-ghost btn-sm';
    b.textContent = '踢出';
    b.setAttribute('data-kick', id);
    b.addEventListener('click', function () { kickNode(id); });
    return b;
  }

  function kickNode(id) {
    // 破坏性操作走 v2 对话框（与其它破坏性动作同一实现：原生 confirm 阻塞渲染且无样式）。
    // **返回 Promise**：让对话框在请求期间保持打开（失败可见、可重试），见 #1405。
    if (!window.v2confirm) { return Promise.resolve(); }
    return window.v2confirm({
      title: '踢出节点？',
      message: '节点 ' + id + ' 将从中继路由与 DHT 中移除，需重新注册才能加入。',
      okText: '踢出', danger: true
    }, function () {
      // 返回 Promise：对话框在请求期间保持打开；失败**重新抛出**让原因显示在框内（可重试）。
      return api.json('DELETE', '/api/hub/nodes/' + encodeURIComponent(id))
        .then(function () {
          if (window.v2toast) { window.v2toast('ok', '已踢出节点 ' + id); }
          loadHub();
        })
        .catch(function (e) {
          banner('v2-hub-state', errText(e, '踢出'), 'warn', errTech(e));
          throw e;
        });
    });
  }

  /** 探测当前凭据角色（admin 才显示踢出按钮）；无权限/接口不可用时保持只读。 */
  function probeAdmin() {
    return api.json('GET', '/api/config')
      .then(function () { return api.json('GET', '/api/credentials'); })
      .then(function () { hubAdmin = true; })
      .catch(function () { hubAdmin = false; });
  }

  function loadHub() {
    if (!api) { return; }
    banner('v2-hub-state', '');
    Promise.all([
      api.json('GET', '/api/hub/nodes').catch(function (e) { throw e; }),
      api.json('GET', '/api/hub/stats').catch(function () { return {}; })
    ]).then(function (r) {
      var body = r[0] || {};
      renderHub(body.nodes || [], r[1] || {});
    }).catch(function (e) {
      renderHub([], {});
      // 读取失败 ≠ 没有节点（2026-12-11 实测）：空态标题写「没有已注册节点」，会与横幅同时出现 ——
      // 两处在说同一件事，而且「没有节点」这个结论是**编造的**（真因是未启用或读不到）。
      // 只留横幅（单一来源），隐藏空态与统计。
      var empty = el('v2-hub-empty');
      if (empty) { empty.hidden = true; }
      var stat = el('v2-hub-stats');
      if (stat) { stat.hidden = true; }
      // **区分「未启用」与「读不到」**：404/501 是能力没开（给可执行出路），
      // 其余（网络/5xx）是真失败 —— 此前一律说「未启用或不可用」，网络故障也会被
      // 说成「未启用」（用户会去查配置，白折腾）。
      var st = (e && typeof e.status === 'number') ? e.status : 0;
      if (st === 404 || st === 501 || st === 503) {
        banner('v2-hub-state', 'Hub 未启用（在配置里设 hub.enabled: true 后重启）', 'warn', errTech(e));
      } else {
        banner('v2-hub-state', errText(e, 'Hub 节点'), 'warn', errTech(e));
      }
    });
  }

  var inited = false;
  function initMesh() {
    if (!inited) {
      var r = el('v2-mesh-refresh'); if (r) { r.addEventListener('click', loadMesh); }
      inited = true;
    }
    if (el('v2-mesh-body')) { loadMesh(); }
  }

  var hubInited = false;
  function initHub() {
    if (!hubInited) {
      var r = el('v2-hub-refresh'); if (r) { r.addEventListener('click', loadHub); }
      hubInited = true;
    }
    if (el('v2-hub-body')) { probeAdmin().then(loadHub); }
  }

  if (typeof window !== 'undefined') { window.v2mesh = { initMesh: initMesh, initHub: initHub }; }
  // node --test 导出（纯函数判据；浏览器侧不参与）。
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { qualityLabel: qualityLabel };
  }
})();
