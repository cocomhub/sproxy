// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 控制台配置分区：GET /api/config 展示 + 仅提交变更字段到 PUT /api/config。
// 服务端可写字段：log_level / log_format / max_storage_bytes / max_upload_bytes /
// max_file_meta_bytes / rate_limit_requests / rate_limit_window / web_tunnel。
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

  var EDITABLE = ['log_level', 'log_format', 'max_storage_bytes', 'max_upload_bytes',
    'max_file_meta_bytes', 'rate_limit_requests', 'rate_limit_window', 'web_tunnel'];

  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */


  /** 只保留与原始值不同的可写字段（PUT 语义：未指定即不改）。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  function diffConfig(orig, next) {
    var out = {};
    EDITABLE.forEach(function (k) {
      if (!(k in next)) { return; }
      var a = orig ? orig[k] : undefined;
      var b = next[k];
      if (typeof b === 'number' && typeof a === 'number') {
        if (a !== b) { out[k] = b; }
        return;
      }
      if (String(a === undefined || a === null ? '' : a) !== String(b === undefined || b === null ? '' : b)) {
        out[k] = b;
      }
    });
    return out;
  }

  /** 字节输入：空/非法/负数 ⇒ null（不提交该字段）。 */
  function parseBytes(text) {
    var t = String(text == null ? '' : text).trim();
    if (!t) { return null; }
    if (!/^\d+$/.test(t)) { return null; }
    var n = Number(t);
    return Number.isSafeInteger(n) && n >= 0 ? n : null;
  }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  function val(id) { var n = el(id); return n ? n.value : ''; }
  function checked(id) { var n = el(id); return n ? n.checked : false; }

  /** 状态横幅：渲染实现统一在 v2/banner.js（`window.v2banner.show`）。 */
  function banner(text, kind, tech) {
    if (window.v2banner) { window.v2banner.show(el('v2-cfg-state'), text, { kind: kind, tech: tech }); return; }
    var box = el('v2-cfg-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  var original = null;

  /**
   * configPrefillAllowed 决定「拿到 /api/config 后能否写进表单」。
   *
   * 判据：`dirty=false` 或显式 `force`。**有未保存改动时不得覆盖**——历史缺陷
   * （2026-12-04，与 meta 编辑框同一类）：`console.js` 每次进入「配置」分区都调
   * `v2config.init()` ⇒ 每进一次就发一次 GET 并无条件 `fill()`；用户改了
   * 「日志文件 / 存储上限」后切走再切回，输入**被服务端旧值静默覆盖**。
   */
  function configPrefillAllowed(dirty, force) {
    return !dirty || !!force;
  }

  // 纯函数导出（node --test）：放在 window 守卫之前不影响浏览器路径。
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { diffConfig: diffConfig, parseBytes: parseBytes, configPrefillAllowed: configPrefillAllowed };
  }

  function fill(cfg) {
    original = cfg;
    var set = function (id, v) { var n = el(id); if (n) { n.value = v == null ? '' : String(v); } };
    set('v2-cfg-log-level', cfg.log_level || 'info');
    set('v2-cfg-log-format', cfg.log_format || 'text');
    set('v2-cfg-log-file', cfg.log_file || '');
    set('v2-cfg-max-storage', cfg.max_storage_bytes || 0);
    set('v2-cfg-max-upload', cfg.max_upload_bytes || 0);
    set('v2-cfg-max-meta', cfg.max_file_meta_bytes || 0);
    set('v2-cfg-rl-req', cfg.rate_limit_requests || '');
    set('v2-cfg-rl-win', cfg.rate_limit_window || '');
    var wt = el('v2-cfg-web-tunnel'); if (wt) { wt.checked = !!cfg.web_tunnel; }

    var facts = el('v2-cfg-facts');
    if (facts) {
      facts.textContent = '';
      [
        ['地址', cfg.addr || '—'],
        ['存储根', cfg.storage_root || '—'],
        ['TLS', cfg.tls_enabled ? '启用' : '未启用'],
        ['版本管理', cfg.versioning_enabled ? ('启用（保留 ' + cfg.versioning_max_versions + ' 版）') : '未启用'],
        ['分块大小', fmt.formatSize(cfg.chunk_size || 0)],
        ['上传会话 TTL', cfg.upload_session_ttl || '—'],
        ['云下载并发', String(cfg.cloud_max_concurrent || 0)],
        ['转存并发', String(cfg.cloud_transfer_concurrency || 0)],
        ['同步阈值', fmt.formatSize(cfg.cloud_sync_threshold || 0)],
        ['日志落盘', cfg.log_file || '未配置（仅 stdout）'],
        ['Hub', cfg.hub_enabled ? '启用' : '未启用'],
        ['AccessKey', cfg.access_keys_set ? '已配置（SproxySig）' : '未配置']
      ].forEach(function (kv) {
        var row = document.createElement('div');
        row.className = 'kv';
        var k = document.createElement('span'); k.className = 'k muted'; k.textContent = kv[0];
        var v = document.createElement('span'); v.className = 'v'; v.textContent = kv[1];
        row.appendChild(k); row.appendChild(v);
        facts.appendChild(row);
      });
    }
    updateHints();
  }

  function updateHints() {
    [['v2-cfg-max-storage', 'v2-cfg-max-storage-hint'],
      ['v2-cfg-max-upload', 'v2-cfg-max-upload-hint'],
      ['v2-cfg-max-meta', 'v2-cfg-max-meta-hint']].forEach(function (p) {
      var hint = el(p[1]);
      if (!hint) { return; }
      var n = parseBytes(val(p[0]));
      hint.textContent = n === null ? '字节（0 = 不限制）' : fmt.formatSize(n);
    });
  }

  function load(force) {
    var tok = latestToken('config');
    api.json('GET', '/api/config')
      .then(function (cfg) {
        if (tok.stale()) { return; }
        if (!configPrefillAllowed(dirty, force)) {
          // 用户有未保存改动 ⇒ 保留输入，并明确告知「没有把服务端值刷进来」。
          banner('有未保存的改动，已保留你的输入（点「重新载入」可丢弃改动并刷新）', 'warn');
          return;
        }
        banner('');
        dirty = false;
        fill(cfg || {});
      })
      .catch(function (e) { banner(errText(e, '配置读取'), 'warn', errTech(e)); });
  }

  function collect() {
    return {
      log_level: val('v2-cfg-log-level'),
      log_format: val('v2-cfg-log-format'),
      log_file: val('v2-cfg-log-file').trim(),
      max_storage_bytes: parseBytes(val('v2-cfg-max-storage')),
      max_upload_bytes: parseBytes(val('v2-cfg-max-upload')),
      max_file_meta_bytes: parseBytes(val('v2-cfg-max-meta')),
      rate_limit_requests: Number(val('v2-cfg-rl-req')) || 0,
      rate_limit_window: val('v2-cfg-rl-win'),
      web_tunnel: checked('v2-cfg-web-tunnel')
    };
  }

  function save() {
    var diff = diffConfig(original, collect());
    Object.keys(diff).forEach(function (k) { if (diff[k] === null) { delete diff[k]; } });
    if (Object.keys(diff).length === 0) {
      banner('没有需要保存的变更。');
      return;
    }
    var body = new TextEncoder().encode(JSON.stringify(diff));
    api.json('PUT', '/api/config', { body: body, contentType: 'application/json' })
      .then(function () {
        banner('');
        if (window.v2toast) { window.v2toast('ok', '配置已更新'); }
        dirty = false; // 已落盘 ⇒ 下一次刷新是权威值
        load(true);
      })
      .catch(function (e) { banner(errText(e, '保存'), 'warn', errTech(e)); });
  }

  // dirty = 用户改过表单且尚未保存（只有保存成功或显式「重新载入」才复位）。
  var dirty = false;

  /** 把表单内的 input/change 都记为「用户改动」。 */
  function markDirty() { dirty = true; }

  var inited = false;

  function init() {
    if (inited) { load(); return; }
    inited = true;
    var btn = el('v2-cfg-save'); if (btn) { btn.addEventListener('click', save); }
    // 「重新载入」= 用户显式丢弃改动 ⇒ force。
    var reset = el('v2-cfg-reset'); if (reset) {
      reset.addEventListener('click', function () { dirty = false; load(true); });
    }
    // 任一字段被编辑即置 dirty：此后的自动刷新不得覆盖（见 configPrefillAllowed）。
    Array.prototype.forEach.call(
      document.querySelectorAll('[data-cspane="config"] input, [data-cspane="config"] select'),
      function (n) {
        n.addEventListener('input', markDirty);
        n.addEventListener('change', markDirty);
      });
    ['v2-cfg-max-storage', 'v2-cfg-max-upload', 'v2-cfg-max-meta'].forEach(function (id) {
      var n = el(id); if (n) { n.addEventListener('input', updateHints); }
    });
    if (el('v2-cfg-facts')) { load(); }
  }

  if (typeof window !== 'undefined') { window.v2config = { init: init, load: load, diffConfig: diffConfig, parseBytes: parseBytes }; }
})();
