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

  /** 字节输入：空 ⇒ null（不提交该字段）。 */
  function parseBytes(text) {
    var t = String(text == null ? '' : text).trim();
    if (!t) { return null; }
    if (!/^\d+$/.test(t)) { return null; }
    var n = Number(t);
    return Number.isSafeInteger(n) && n >= 0 ? n : null;
  }

  /**
   * parseBytesStrict 区分「空（沿用服务端现值）」与「填错（必须报错）」。
   *
   * 为什么需要（2026-12-07，人工使用体验）：此前非法文本与空值都返回 null ⇒ 字段被**静默丢弃**：
   * 用户填了 `1G`，点保存得到「没有需要保存的变更」（或与其它改动一起保存时这一项悄悄没生效），
   * 用户会以为已经改成 1G 了。
   *
   * @returns {{ok: boolean, value: (number|null), error: string}}
   */
  function parseBytesStrict(text) {
    var t = String(text == null ? '' : text).trim();
    if (!t) { return { ok: true, value: null, error: '' }; }
    if (!/^\d+$/.test(t)) {
      return { ok: false, value: null, error: '必须是纯字节数（只允许数字，如 1073741824）' };
    }
    var n = Number(t);
    if (!Number.isSafeInteger(n) || n < 0) {
      return { ok: false, value: null, error: '数值过大（超出可安全表示的整数范围）' };
    }
    return { ok: true, value: n, error: '' };
  }

  /**
   * parseCountStrict 非负整数输入（`0` 有业务语义，例如「限流请求数 0 = 关闭」）。
   *
   * 此前是 `Number(raw) || 0`：填 `abc` 得到 **0 = 关闭限流**（安全能力被静默关掉）。
   *
   * @returns {{ok: boolean, value: number, error: string}}
   */
  function parseCountStrict(text, label) {
    var t = String(text == null ? '' : text).trim();
    if (!t) { return { ok: false, value: 0, error: (label || '数值') + '不能为空（0 表示关闭）' }; }
    if (!/^\d+$/.test(t)) {
      return { ok: false, value: 0, error: (label || '数值') + '必须是非负整数（0 表示关闭）' };
    }
    var n = Number(t);
    if (!Number.isSafeInteger(n)) {
      return { ok: false, value: 0, error: (label || '数值') + '数值过大' };
    }
    return { ok: true, value: n, error: '' };
  }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  function val(id) { var n = el(id); return n ? n.value : ''; }
  function checked(id) { var n = el(id); return n ? n.checked : false; }

  // bannerSeq：每次写横幅自增。`load()` 是异步的，若它早于一次**更新的**动作（如保存失败的
  // 校验错误）发起、却在其后落地，就会用「有未保存的改动…」覆盖掉更新的错误提示
  // （实测 e2e：非法值的字段错误被这句覆盖 ⇒ 用户看不到真正原因）。用序号做「谁更新」判据。
  var bannerSeq = 0;

  /** 状态横幅：渲染实现统一在 v2/banner.js（`window.v2banner.show`）。 */
  function banner(text, kind, tech) {
    bannerSeq += 1;
    if (window.v2banner) { window.v2banner.show(el('v2-cfg-state'), text, { kind: kind, tech: tech }); return; }
    var box = el('v2-cfg-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  var original = null;

  /**
   * 回填判据与编辑态跟踪：**唯一实现**在 v2/dirty-guard.js（三处消费方同一判据）。
   * 未加载时退化为「有改动就不覆盖」的保守实现（不阻塞功能）。
   */
  var cfgEdits = (typeof window !== 'undefined' && window.v2dirty)
    ? window.v2dirty.track()
    : { mark: function () { dirty = true; }, reset: function () { dirty = false; }, dirty: function () { return dirty; } };

  function configPrefillAllowed(force) {
    var d = (typeof window !== 'undefined') ? window.v2dirty : null;
    if (d) { return d.allowPrefill(cfgEdits.dirty(), { force: !!force }); }
    return !cfgEdits.dirty() || !!force;
  }

  function fill(cfg) {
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
    // **基线必须是「表单此刻显示的规范化值」**，不能直接用服务端原始 JSON：
    // 未配置的键在原始 JSON 里不存在，而表单显示的是默认值（info/text/0）⇒ diff 会把
    // 「没有配置」误判成用户改动（实测：只改日志级别，却连带提交了 log_format）。
    var baseline = collect();
    original = baseline.ok ? baseline.fields : (cfg || {});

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

  /** load 重新拉取配置；**返回 Promise**（保存后要用它串「已提交字段」横幅，避免被本函数的 banner('') 清掉）。 */
  function load(force) {
    var tok = latestToken('config');
    var seqAtStart = bannerSeq;
    return api.json('GET', '/api/config')
      .then(function (cfg) {
        if (tok.stale()) { return; }
        if (!configPrefillAllowed(force)) {
          // 用户有未保存改动 ⇒ 保留输入，并明确告知「没有把服务端值刷进来」。
          // 但若本次加载**发起之后**已有更新的横幅（例如刚发生的保存校验错误），不能覆盖它。
          if (bannerSeq !== seqAtStart) { return; }
          banner('有未保存的改动，已保留你的输入（点「重新载入」可丢弃改动并刷新）', 'warn');
          return;
        }
        banner('');
        clearDirty();
        fill(cfg || {});
      })
      .catch(function (e) { banner(errText(e, '配置读取'), 'warn', errTech(e)); });
  }

  /**
   * collect 读取表单并**显式校验**数字字段。
   * 返回 `{ok, fields, error}`：`ok=false` ⇒ 调用方必须中止保存并把 `error` 显示在页面横幅里
   * （静默丢弃/静默归零都会让用户以为已经改成功了）。
   */
  function collect() {
    var storage = parseBytesStrict(val('v2-cfg-max-storage'));
    if (!storage.ok) { return { ok: false, field: 'v2-cfg-max-storage', error: '存储上限：' + storage.error }; }
    var upload = parseBytesStrict(val('v2-cfg-max-upload'));
    if (!upload.ok) { return { ok: false, field: 'v2-cfg-max-upload', error: '上传上限：' + upload.error }; }
    var meta = parseBytesStrict(val('v2-cfg-max-meta'));
    if (!meta.ok) { return { ok: false, field: 'v2-cfg-max-meta', error: 'Meta 上限：' + meta.error }; }
    var rlReq = parseCountStrict(val('v2-cfg-rl-req'), '限流请求数');
    if (!rlReq.ok) { return { ok: false, field: 'v2-cfg-rl-req', error: rlReq.error }; }
    return {
      ok: true,
      error: '',
      fields: {
        log_level: val('v2-cfg-log-level'),
        log_format: val('v2-cfg-log-format'),
        log_file: val('v2-cfg-log-file').trim(),
        max_storage_bytes: storage.value,
        max_upload_bytes: upload.value,
        max_file_meta_bytes: meta.value,
        rate_limit_requests: rlReq.value,
        rate_limit_window: val('v2-cfg-rl-win'),
        web_tunnel: checked('v2-cfg-web-tunnel')
      }
    };
  }

  /** clearFieldMarks 清掉上一轮的字段级错误标记（每次保存前调用）。 */
  function clearFieldMarks() {
    ['v2-cfg-max-storage', 'v2-cfg-max-upload', 'v2-cfg-max-meta', 'v2-cfg-rl-req'].forEach(function (id) {
      var n = el(id);
      if (!n) { return; }
      n.removeAttribute('aria-invalid');
      n.removeAttribute('aria-describedby');
    });
  }

  /**
   * markFieldError 把校验错误**关联到具体输入框**。
   *
   * 缺陷（2026-12-10 实测）：非法值只在页面横幅里说一句「存储上限：必须是纯字节数」，
   * 输入框既没有 `aria-invalid` 也没有 `aria-describedby`、焦点也没移过去 ⇒
   * 读屏用户不知道是哪一栏错了，键盘用户还得自己找。
   */
  function markFieldError(id) {
    var n = el(id);
    if (!n) { return; }
    n.setAttribute('aria-invalid', 'true');
    n.setAttribute('aria-describedby', 'v2-cfg-state');
    if (n.focus) { n.focus(); }
    if (n.select) { n.select(); }
  }

  /** FIELD_LABELS 提交摘要用的字段中文名（与表单标签一致；无映射时回落字段名）。 */
  var FIELD_LABELS = {
    log_level: '日志级别', log_format: '日志格式', log_file: '日志文件',
    max_storage_bytes: '存储上限', max_upload_bytes: '上传上限', max_file_meta_bytes: 'Meta 上限',
    rate_limit_requests: '限流请求数', rate_limit_window: '限流窗口', web_tunnel: 'Web 隧道'
  };

  /**
   * formatDiffSummary 把「将要/已经提交的字段」写成人话（2026-12-11 实测缺口）。
   *
   * 为什么需要：保存按钮旁只写「仅提交变更字段」，但用户看不到**到底提交了哪几个** ——
   * 保存成功后只弹一句「配置已更新」，改错字段也无从察觉。这里把字段名列出来
   * （成功的横幅与 toast 共用同一份摘要，避免两处措辞漂移）。
   */
  /** tp 整句模板 + 命名占位符（不拼接：i18n-coverage 会把拼接碎片当漏翻词条）。 */
  function tp(tpl, params) {
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    if (I && I.tp) { return I.tp(tpl, params); }
    var out = tpl;
    Object.keys(params || {}).forEach(function (k) {
      out = out.replace('{{' + k + '}}', String(params[k]));
    });
    return out;
  }

  function formatDiffSummary(diff) {
    var keys = Object.keys(diff || {});
    if (!keys.length) { return ''; }
    var names = keys.map(function (k) { return FIELD_LABELS[k] || k; });
    return tp('{{names}}（共 {{n}} 个字段）', { names: names.join('、'), n: keys.length });
  }

  function save() {
    var collected = collect();
    if (!collected.ok) {
      clearFieldMarks();
      banner(collected.error, 'warn');
      if (collected.field) { markFieldError(collected.field); }
      return;
    }
    clearFieldMarks();
    var diff = diffConfig(original, collected.fields);
    Object.keys(diff).forEach(function (k) { if (diff[k] === null) { delete diff[k]; } });
    if (Object.keys(diff).length === 0) {
      banner('没有需要保存的变更。');
      return;
    }
    var body = new TextEncoder().encode(JSON.stringify(diff));
    api.json('PUT', '/api/config', { body: body, contentType: 'application/json' })
      .then(function () {
        // 成功也要说清「提交了哪几个字段」：此前只有一句「配置已更新」，改错字段无从察觉。
        var summary = formatDiffSummary(diff);
        if (window.v2toast) {
          window.v2toast('ok', summary
            ? tp('配置已更新（{{n}} 个字段）', { n: Object.keys(diff).length })
            : tp('配置已更新', {}));
        }
        clearDirty(); // 已落盘 ⇒ 下一次刷新是权威值
        // **必须在 load 之后**写摘要：load 的开头会 `banner('')` 清空横幅（实测摘要被吞）。
        return load(true).then(function () {
          if (summary) { banner(tp('已提交：{{summary}}', { summary: summary })); }
        });
      })
      .catch(function (e) { banner(errText(e, '保存'), 'warn', errTech(e)); });
  }

  /**
   * syncDirtyBadge 显示/隐藏「未保存的改动」标记（2026-12-11 实测缺口）。
   *
   * 为什么需要：dirty 跟踪此前只用于**阻断异步回填**（`allowPrefill`）—— 用户改完字段后界面
   * 一点变化都没有，只有某次刷新被阻断时才冒出一条横幅。用户无法判断「我改了到底存没存」。
   * 与设置面板、卷规则编辑同一语义：编辑即标记、保存/重新载入即清除。
   */
  function syncDirtyBadge(on) {
    var badge = el('v2-cfg-dirty');
    if (badge) { badge.hidden = !on; }
    // 供门禁/e2e 断言（不依赖颜色或文案）。
    var pane = document.querySelector('[data-cspane="config"]');
    if (pane) { pane.setAttribute('data-dirty', on ? '1' : '0'); }
  }

  /** markDirty 唯一的「记脏」出口（必须同时更新标记；不要绕过它单独改 dirty）。 */
  function markDirty() {
    cfgEdits.mark();
    syncDirtyBadge(true);
  }

  /** clearDirty 唯一的「清脏」出口（保存成功 / 重新载入）。 */
  function clearDirty() {
    cfgEdits.reset();
    syncDirtyBadge(false);
  }

  var inited = false;

  function init() {
    if (inited) { load(); return; }
    inited = true;
    var btn = el('v2-cfg-save'); if (btn) { btn.addEventListener('click', save); }
    // 「重新载入」= 用户显式丢弃改动 ⇒ force。
    var reset = el('v2-cfg-reset'); if (reset) {
      reset.addEventListener('click', function () { clearDirty(); load(true); });
    }
    // 任一字段被编辑即置 dirty：此后的自动刷新不得覆盖（见 configPrefillAllowed）。
    Array.prototype.forEach.call(
      document.querySelectorAll('[data-cspane="config"] input, [data-cspane="config"] select'),
      function (n) {
        n.addEventListener('input', function () { markDirty(); });
        n.addEventListener('change', function () { markDirty(); });
      });
    ['v2-cfg-max-storage', 'v2-cfg-max-upload', 'v2-cfg-max-meta'].forEach(function (id) {
      var n = el(id); if (n) { n.addEventListener('input', updateHints); }
    });
    if (el('v2-cfg-facts')) { load(); }
  }

  if (typeof window !== 'undefined') { window.v2config = { init: init, load: load, diffConfig: diffConfig, parseBytes: parseBytes, parseBytesStrict: parseBytesStrict, parseCountStrict: parseCountStrict, syncDirtyBadge: syncDirtyBadge }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { diffConfig: diffConfig, parseBytes: parseBytes,
      parseBytesStrict: parseBytesStrict, parseCountStrict: parseCountStrict,
      formatDiffSummary: formatDiffSummary, FIELD_LABELS: FIELD_LABELS };
  }
})();
