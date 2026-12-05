/* SPDX-License-Identifier: Apache-2.0 */
/* global module */
/*
 * user-volumes.js —— 用户卷面板纯渲染模块（与 DOM/网络完全隔离，可 node:test 直测）。
 *
 * 隔离原则（同 app-render.js）：
 *   1. 纯函数生成 HTML 字符串 / 解析，不碰 DOM、不读模块状态、不碰全局；
 *   2. app.js 只做 DOM 写入与网络/流程，凡此处有的函数一律走本模块（userVolumes.*）；
 *   3. 本文件 UMD：浏览器挂全局 userVolumes，Node module.exports 可 require。
 *      顶层无任何副作用（不引用 document/window/localStorage）。
 */
(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.userVolumes = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  // ---- 基础工具（纯，本模块内聚） ----
  function escHtml(s) {
    return String(s == null ? '' : s).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;');
  }

  // 与 app-render.formatSize 同语义（GB 档）：<1KB → "N B"；<1MB → KB；<1GB → MB；否则 GB。
  function formatSize(n) {
    if (n == null) return '-';
    if (n < 1024) return n + ' B';
    if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
    if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MB';
    return (n / 1073741824).toFixed(2) + ' GB';
  }

  // ---- 用户卷表格（GET /api/volumes/user → 列表渲染） ----
  // 列：卷名 / 类型 / 容量 / 已用 / 缓存 / 操作（删除）。owner 由服务端按认证派生，客户端不显示。
  // 「缓存」列复用 cache-pools.js 的 cacheExtraText（extra.cache 摘要，格式化唯一实现）。
  // 解析只认全局 `cachePools`（cache-pools.js 是唯一发布点）；CJS/Node 下由首次 require 发布。
  if (typeof module === 'object' && module.exports) { require('./cache-pools.js'); }

  function cacheExtraSummary(extra) {
    var p = typeof cachePools !== 'undefined' ? cachePools : null;
    return p && p.cacheExtraText ? p.cacheExtraText(extra) : '-';
  }

  /**
   * unavailableBadgeHtml 渲染「记录存在但装配失败」的徽标 + 原因 + 可操作建议。
   *
   * 为什么必须有（2026-12-05 生产实测）：用户卷 `vault` 因源路径与另一个卷冲突装配失败，
   * 服务端只打一条启动 WARN，列表里看不出任何异常 ⇒ 用户以为卷可用、读不到数据还查不出原因。
   * 服务端现已返回 `state`/`reason`，此处把原因**翻译成可操作建议**（原文太长且是内部术语）。
   */
  function unavailableBadgeHtml(v) {
    if (!v || v.state !== 'disabled') { return ''; }
    const tip = resolveTip(v.reason);
    const title = escHtml(String(v.reason || '装配失败'));
    return '<span title="' + title + '" style="margin-left:6px;padding:1px 6px;border-radius:8px;' +
      'font-size:11px;font-weight:500;color:#d29922;border:1px solid #d29922;">不可用</span>' +
      (tip ? '<div style="font-weight:400;font-size:11px;color:#d29922;margin-top:2px;">' + escHtml(tip) + '</div>' : '');
  }

  /**
   * resolveTip 把服务端原因映射成「怎么做」（未匹配 ⇒ 空串，不编造）。
   *
   * 实现委托 `volHints.disabledVolumeTip`（共享模块）：v2 控制台用同一份 —— 避免两个 UI
   * 对同一条原因的措辞漂移（本仓「同语义两实现」的教训）。
   */
  function resolveTip(reason) {
    var h = null;
    if (typeof volHints !== 'undefined' && volHints) {
      h = volHints; // 浏览器：<script> 先加载 vol-hints.js
    } else if (typeof require === 'function') {
      try { h = require('./vol-hints.js'); } catch (e) { h = null; } // Node 测试
    }
    if (h && typeof h.disabledVolumeTip === 'function') {
      return h.disabledVolumeTip(reason);
    }
    return ''; // 共享模块未加载：不给建议（宁缺勿编造）
  }

  function userVolumesTableHtml(vols) {
    if (!vols || vols.length === 0) {
      return '<div class="empty-msg">暂无用户卷，点击上方「创建用户卷」添加。</div>';
    }
    let html = '<table style="width:100%;border-collapse:collapse;font-size:14px;">';
    html += '<thead><tr style="background:var(--bg-hover);">';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">卷名</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">类型</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">容量</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">已用</th>';
    html += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">缓存</th>';
    html += '<th style="padding:6px 8px;text-align:center;border-bottom:1px solid var(--border-color);">操作</th>';
    html += '</tr></thead><tbody>';
    for (const v of vols || []) {
      const capTxt = v.capacity > 0 ? formatSize(v.capacity) : '不限';
      const usageTxt = (v.usage || 0) > 0 ? formatSize(v.usage) : '0';
      html += '<tr>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-weight:600;">' +
        escHtml(v.name) + unavailableBadgeHtml(v) + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;color:var(--text-secondary);">' + escHtml(v.type || '-') + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + capTxt + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;color:var(--text-secondary);">' + usageTxt + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;color:var(--text-muted);">' + escHtml(cacheExtraSummary(v.extra)) + '</td>';
      html += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);text-align:center;">';
      html += '<button type="button" class="btn btn-danger btn-sm" data-action="delete-user-volume" data-name="' + escHtml(v.name) + '" style="padding:2px 8px;font-size:12px;">删除</button>';
      html += '</td>';
      html += '</tr>';
    }
    html += '</tbody></table>';
    return html;
  }

  // ---- 创建用户卷表单（POST /api/volumes/user 前置交互） ----
  // types = 已注册 backend 类型数组（服务端 /api/volumes 无该列表时用默认 ['baidupcs']）。
  // backendOptionsHtml 渲染 <option> 列表（V4 动态下拉：/api/backends 返回类型填充）。
  // 空列表 → 空字符串（调用方保留静态默认下拉）。
  function backendOptionsHtml(types) {
    const t = types || [];
    return t.map(function (x) {
      // V4 适配（Task 5 破坏性变更）：/api/backends 现返回 {type, category, fields}
      // 对象数组（此前为 []string）——对对象取 x.type；兼容字符串形态（默认回落与
      // 历史调用零回归），保证下拉 value/text 恒为类型字符串而非 "[object Object]"。
      const name = (x && typeof x === 'object' && !Array.isArray(x)) ? (x.type || '') : x;
      return '<option value="' + escHtml(name) + '">' + escHtml(name) + '</option>';
    }).join('');
  }

  function createUserVolumeFormHtml(types) {
    const t = types && types.length ? types : ['baidupcs'];
    const opts = t.map(function (x) { return '<option value="' + escHtml(x) + '">' + escHtml(x) + '</option>'; }).join('');
    return '<div style="margin-bottom:12px;padding:12px;border:1px solid var(--border-color);border-radius:6px;">'
      + '<div style="font-weight:600;margin-bottom:8px;">创建用户卷</div>'
      + '<div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;">'
      + '<input type="text" id="uv-name" placeholder="卷名（唯一）" style="padding:6px 8px;border:1px solid var(--border-color);border-radius:4px;background:var(--bg-input, var(--bg-container));color:var(--text-primary);" />'
      + '<select id="uv-type" style="padding:6px 8px;border:1px solid var(--border-color);border-radius:4px;background:var(--bg-input, var(--bg-container));color:var(--text-primary);">' + opts + '</select>'
      + '<input type="text" id="uv-capacity" placeholder="容量（如 100GiB，留空不限）" style="padding:6px 8px;border:1px solid var(--border-color);border-radius:4px;background:var(--bg-input, var(--bg-container));color:var(--text-primary);" />'
      + '<input type="text" id="uv-extra" placeholder="extra JSON（如 {&quot;bduss&quot;:&quot;...&quot;}）" style="padding:6px 8px;border:1px solid var(--border-color);border-radius:4px;background:var(--bg-input, var(--bg-container));color:var(--text-primary);flex:1 1 220px;" />'
      + '<button type="button" id="uv-create-btn" class="btn btn-primary" style="padding:6px 12px;">创建</button>'
      + '</div>'
      + '<div id="uv-create-msg" style="font-size:12px;color:var(--text-muted);margin-top:6px;"></div>'
      + '</div>';
  }

  // ---- extra JSON 解析（--extra / Web 表单共用语义） ----
  // 返回 {error: <msg>} 表示非法（非 JSON / 非对象）；合法返回解析后的对象（空串 → {}）。
  function parseExtra(jsonStr) {
    const s = String(jsonStr == null ? '' : jsonStr).trim();
    if (s === '') return {};
    let parsed;
    try {
      parsed = JSON.parse(s);
    } catch (e) {
      return { error: 'extra 必须是合法 JSON 对象: ' + e.message };
    }
    if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return { error: 'extra 必须是 JSON 对象（非数组/标量）' };
    }
    return parsed;
  }

  return {
    userVolumesTableHtml,
    unavailableBadgeHtml,
    resolveTip,
    createUserVolumeFormHtml,
    backendOptionsHtml,
    parseExtra,
  };
});
