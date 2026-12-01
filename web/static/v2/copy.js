// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 复制到剪贴板的**唯一实现**（`v2copy`），并把「错误 → 可粘贴诊断文本」也收在这里。
//
// 动机（2026-11-30，同类重复实现第 3 次）：
//   - `console.js` 自己写了一份 `copyText`（含 fallback 提示）；
//   - `files-inspector.js`（复制分享链接）与 `shares-console.js`（复制分享 URL）各写一份
//     `navigator.clipboard.writeText(...)`，**没有**「不支持/失败」的分支 —— 在 http 页面
//     或不支持剪贴板的环境里点了毫无反应（用户以为按钮坏了）；
//   - 旧页 `app.js` 还有 3 处。
//
// 因此把「写剪贴板 + 四种结局的提示」收敛为单一实现：
//   成功 / 不支持（无 clipboard API）/ 被拒（权限/非安全上下文）/ 文本为空
//
// 另外提供 `diagnostic(err, op)`：把一次失败拼成**可直接粘贴给同事/工单**的多行文本
// （用户语言 + 技术原文 + 页面上下文 + 时间）—— 此前只有「事项」有诊断文本，
// 其余（上传失败 / 列表加载失败 / 保存失败）用户**无从复制**原始原因。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2copy = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** 已注入的工具层（node 单测经 `setUtil` 注入；浏览器经 shell.js configure）。 */
  var injectedUtil = null;

  /** 取工具层装配器（延后解析全局，node 侧仍可降级）。 */
  function U() {
    if (injectedUtil) { return injectedUtil; }
    if (typeof window !== 'undefined' && window && window.v2util) { return window.v2util; }
    if (typeof globalThis !== 'undefined' && globalThis && globalThis.v2util) { return globalThis.v2util; }
    return null;
  }

  /** 注入工具层（node 单测用；浏览器不调用）。 */
  function setUtil(u) { injectedUtil = u || null; }

  /**
   * 复制文本。
   *
   * @param {string} text 待复制文本（空 ⇒ 直接返回，不误导用户）
   * @param {{okMsg?:string, silent?:boolean}} [opts]
   * @returns {Promise<boolean>} 是否复制成功（不抛异常：调用方通常不关心失败原因）
   */
  function text(body, opts) {
    var o = opts || {};
    var s = String(body == null ? '' : body);
    // 依赖经 v2util（工具层唯一入口）；未装配时降级为无提示（不崩）。
    var t = U() ? U().dep('toast') : null;
    var say = function (kind, msg) { if (t && !o.silent) { t(kind, msg); } };
    if (!s) {
      say('warn', '没有可复制的内容');
      return Promise.resolve(false);
    }
    if (typeof navigator === 'undefined' || !navigator.clipboard || !navigator.clipboard.writeText) {
      // http 页面 / 老浏览器：明确告诉用户为什么点了没反应。
      say('warn', '当前环境不允许访问剪贴板（需 https 或浏览器授权），请手动选择文本复制');
      return Promise.resolve(false);
    }
    return navigator.clipboard.writeText(s).then(function () {
      say('ok', o.okMsg || '已复制');
      return true;
    }, function (e) {
      // NotAllowedError（无用户手势/权限拒绝）是最常见的失败原因。
      say('warn', '复制失败：' + ((e && e.message) || '浏览器拒绝了剪贴板访问') + '，请手动选择文本复制');
      return false;
    });
  }

  /**
   * 生成可粘贴的诊断文本（一次失败）。
   *
   * @param {*} err Error 或任意值（服务端返回的错误对象也行）
   * @param {string} [op] 操作名（如「删除」「加载」）
   * @param {{extra?:Object, href?:string}} [opts] extra：附加键值（如 文件名/卷/任务 id）
   * @returns {string} 多行纯文本
   */
  function diagnostic(err, op, opts) {
    var o = opts || {};
    // 走工具层依赖（v2util.dep('err')）；未装配时降级为原文。
    var v2err = U() ? U().dep('err') : null;
    var raw = (err && err.message) || (typeof err === 'string' ? err : String(err || ''));
    var info = v2err ? v2err.info(err, op) : { text: raw, tech: raw, kind: 'error' };
    var lines = [];
    lines.push('操作: ' + (op || '—'));
    lines.push('用户可见: ' + (info.text || '—'));
    lines.push('技术原文: ' + (info.tech || raw || '—'));
    if (info.kind) { lines.push('分类: ' + info.kind); }
    var extra = o.extra || {};
    Object.keys(extra).forEach(function (k) {
      var v = extra[k];
      if (v === undefined || v === null || v === '') { return; }
      lines.push(k + ': ' + v);
    });
    var href = o.href;
    if (href === undefined && typeof window !== 'undefined' && window.location) { href = window.location.hash || window.location.pathname; }
    if (href) { lines.push('位置: ' + href); }
    lines.push('时间: ' + new Date().toISOString());
    return lines.join(String.fromCharCode(10));
  }

  /** 复制诊断文本（`diagnostic` + `text` 的组合，最常用）。 */
  function copyDiagnostic(err, op, opts) {
    return text(diagnostic(err, op, opts), { okMsg: '已复制诊断信息' });
  }

  return { text: text, diagnostic: diagnostic, copyDiagnostic: copyDiagnostic, setUtil: setUtil };
});
