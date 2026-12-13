// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 写操作（P1b）纯逻辑：名称校验与请求参数构造，便于 Node 单测。
// 服务端仍是最终裁决（ValidateFilePath）；这里只做前置拦截，减少无谓请求。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2ops = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  var BAD_CHARS = /[\\/:*?"<>|\u0000-\u001f]/;

  /** 校验单段名称（目录/重命名新名）：空、含分隔符/保留字符、. / .. 均拒绝。 */
  function validateName(name) {
    var s = String(name == null ? '' : name).trim();
    if (!s) { return { ok: false, reason: '名称不能为空' }; }
    if (s === '.' || s === '..') { return { ok: false, reason: '名称不能是 . 或 ..' }; }
    if (BAD_CHARS.test(s)) { return { ok: false, reason: '名称不能包含 \\ / : * ? " < > | 或控制字符' }; }
    if (s.length > 255) { return { ok: false, reason: '名称过长（>255）' }; }
    return { ok: true, name: s };
  }

  /**
   * isHeaderSafe 判断字符串能否原样放进 HTTP 头。
   *
   * fetch 只接受 **ISO-8859-1**（码点 ≤ 0xFF、无控制字符）：中文/日文/emoji 名塞进
   * `X-File-Path` 会直接抛 `TypeError: Failed to read the 'headers' property … String contains
   * non ISO-8859-1 code point`，用户看到的是浏览器内部错误（2026-12-12 实测：
   * 上传「中文 文件 (1).txt」必失败，而中文正是本产品的主要文件名语言）。
   */
  function isHeaderSafe(s) {
    var str = String(s == null ? '' : s);
    for (var i = 0; i < str.length; i += 1) {
      var c = str.charCodeAt(i);
      if (c > 0xff || c < 0x20 || c === 0x7f) { return false; }
    }
    return true;
  }

  /**
   * uploadHeaders 返回简单上传的请求头（与服务端 /upload 契约一致）。
   *
   * 路径头的选择：
   *  - 纯 ASCII ⇒ `X-File-Path: <rel>`（历史契约）；
   *  - 含非 Latin-1（中文/日文/emoji）⇒ `X-File-Path-Enc: encodeURIComponent(rel)`。
   *
   * 为什么不干脆省略、让 multipart 的 `filename` 兜底：Go 的 `Part.FileName()` 会归一成
   * `filepath.Base`，**子目录会丢**（实测 `sub/子目录 文件.txt` 落到了根目录）。编码头的值全是
   * ASCII，服务端解码后按原路径落盘（`pkg/files/write.go` 以编码头为最高优先级）。
   */
  function uploadHeaders(relPath, checksum, mtimeMs) {
    var h = {
      'X-File-Checksum': checksum,
      'X-File-MTime': String((Number(mtimeMs) || Date.now()) * 1e6)
    };
    var rel = String(relPath == null ? '' : relPath);
    if (!rel) { return h; }
    if (isHeaderSafe(rel)) { h['X-File-Path'] = rel; }
    else { h['X-File-Path-Enc'] = encodeURIComponent(rel); }
    return h;
  }

  /** 删除/重命名共用：目录无 checksum 时传空串（服务端对目录不校验内容）。 */
  function checksumHeader(checksum) {
    return { 'X-File-Checksum': checksum || '' };
  }

  /**
   * 校验**相对路径**名称（重命名时允许 `a/b/new` 表示移动到子目录）。
   * 逐段校验：空段/`.`/`..`/保留字符均拒绝；长度按整串 ≤ 1024。
   */
  function validateRelativePath(input) {
    var raw = String(input == null ? '' : input).trim().replace(/^\/+/, '');
    if (!raw) { return { ok: false, reason: '名称不能为空' }; }
    if (raw.length > 1024) { return { ok: false, reason: '路径过长（>1024）' }; }
    var segs = raw.split('/');
    if (segs.length > 64) { return { ok: false, reason: '目录层级过深（>64）' }; }
    for (var i = 0; i < segs.length; i += 1) {
      var s = segs[i];
      if (!s) { return { ok: false, reason: '路径中不能有空段' }; }
      if (s === '.' || s === '..') { return { ok: false, reason: '路径不能包含 . 或 ..' }; }
      if (BAD_CHARS.test(s)) { return { ok: false, reason: '名称不能包含 \ / : * ? " < > | 或控制字符' }; }
      if (s.length > 255) { return { ok: false, reason: '单段名称过长（>255）' }; }
    }
    return { ok: true, name: segs.join('/') };
  }

  // 模板替换：唯一实现 `v2/dom.js`（`tp`）；node 单测走 require。
  var tpText = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.tp
    : (typeof require === 'function' ? require('./dom.js').tp : function (tpl) { return String(tpl == null ? '' : tpl); });

  /**
   * batchFailSummary 汇总批量操作的**逐项**结果：成功数 / 总数 / 失败清单。
   *
   * 为什么要说清「哪几项、为什么」：此前只 toast 「重命名成功 1/2」——
   * 用户知道有一项没过，却不知道是哪一项、什么原因（2026-12-13 实测）。
   *
   * @param {Array<{filename?:string, success?:boolean, message?:string}>} results
   * @param {number} [max] 气泡里最多列几条（其余折算成「另有 N 项」，完整清单进 title）
   * @returns {{total:number, ok:number, failed:string[], more:number}}
   */
  function batchFailSummary(results, max) {
    var list = Array.isArray(results) ? results : [];
    var ok = 0;
    var failed = [];
    list.forEach(function (r) {
      if (!r) { failed.push(tpText('{{name}}（{{reason}}）', { name: '?', reason: '失败' })); return; }
      // **字段名兼容两处调用方**（收敛，2026-12-13）：
      //  - 文件批量重命名：`{filename, success, message}`
      //  - 云端任务批量动作（服务端 `results[]`）：`{task_id, ok, error}`
      // 不解析文案，只认字段名。
      var succeeded = (r.success !== undefined) ? !!r.success : !!r.ok;
      if (succeeded) { ok += 1; return; }
      var name = r.filename || r.task_id || r.id || '?';
      var why = r.message || r.error || '失败';
      // 整句模板 + 命名占位符（拼接会让英文模式留下中文括号/碎片，i18n 门禁会红）。
      failed.push(tpText('{{name}}（{{reason}}）', { name: name, reason: why }));
    });
    var cap = Number(max) > 0 ? Number(max) : 3;
    return { total: list.length, ok: ok, failed: failed.slice(0, cap), more: Math.max(0, failed.length - cap) };
  }

  /** 选择集合 → 待删除路径列表（保持稳定顺序，去重）。 */
  function selectedPaths(names) {
    var seen = Object.create(null);
    var out = [];
    (names || []).forEach(function (n) {
      var s = String(n || '');
      if (!s || seen[s]) { return; }
      seen[s] = true;
      out.push(s);
    });
    return out;
  }

  return {
    validateName: validateName,
    validateRelativePath: validateRelativePath,
    uploadHeaders: uploadHeaders,
    batchFailSummary: batchFailSummary,
    isHeaderSafe: isHeaderSafe,
    checksumHeader: checksumHeader,
    selectedPaths: selectedPaths
  };
});
