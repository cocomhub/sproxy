// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 连接设置：AccessKey/Secret 保存与校验、TOTP 登录（复用 login.js 流程）、
// Web 隧道开关（PUT /api/config web_tunnel）。凭据仍写旧版三键，v2 不新增存储。
'use strict';

(function () {
  if (typeof document === 'undefined') { return; }

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  var api = window.v2api, creds = window.sharedCreds;
  if (!api || !creds) { return; }
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  // login.js 的凭据端点走 sclientTransport.coreRequest（旧版由 app.js 注入）；v2 用裸 fetch
  // 适配同一协议：公开端点（/api/credentials/*）不需签名，返回 {status, body} 供其解析。
  if (!window.sclientTransport) {
    window.sclientTransport = {
      coreRequest: function (method, path, opts) {
        var o = opts || {};
        var init = { method: method, credentials: 'same-origin', headers: Object.assign({}, o.headers || {}) };
        if (o.bodyBytes) { init.body = o.bodyBytes; }
        return fetch(path, init).then(function (resp) {
          return resp.arrayBuffer().then(function (buf) {
            return { status: resp.status, body: new Uint8Array(buf) };
          });
        });
      }
    };
  }

  /** 状态横幅：唯一实现 `v2/banner.js`（`bind` 固定目标 ⇒ 参数顺序只有一种）。 */
  var banner = (typeof window !== 'undefined' && window.v2banner) ?
    window.v2banner.bind('v2-set-state') : function () {};

  // toast：唯一实现 `v2/toast.js`（`window.v2toast`）；未装配时静默放行（不伪造结果）。
  var toast = (typeof window !== 'undefined' && window.v2toast) ? window.v2toast : function () {};

  function fillCreds() {
    var c = creds.loadCreds(window.sessionStorage);
    var ak = el('v2-set-ak'), sk = el('v2-set-sk'), id = el('v2-set-id');
    if (ak) { ak.value = c ? c.ak : ''; }
    if (sk) { sk.value = c ? c.sk : ''; }
    if (id) { id.value = c ? c.entryID : ''; }
    var last = el('v2-set-totp-ak');
    if (last && !last.value) {
      var v = '';
      try { v = sessionStorage.getItem('sproxy_last_ak') || ''; } catch (e) { v = ''; }
      last.value = v;
    }
  }

  /**
   * inflightGuard 写操作在途保护（唯一实现 `v2/inflight.js`；未加载时退化为直接调用）。
   *
   * 为什么需要（2026-12-07，人工使用体验）：设置面板的四个写按钮此前**都没有**在途保护 ——
   * 慢网络下"没反馈 ⇒ 连点"会把同一个 PUT 发好几次（凭据校验、TOTP 注册、隧道开关、偏好各一条）。
   */
  // **必须透传 opts**：本地 2 参包装会把 `{ label: '处理中…' }` 静默丢掉，
  // 于是按钮只变灰、文案不变（实测：卷「刷新」按钮忙碌时仍显示「刷新」，
  // 用户以为没反应 ⇒ 连点 ⇒ 重复全量重扫）。这里直接委托唯一实现。
  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  /**
   * afterIdentityChange：身份变化后统一刷新（唯一实现）。
   *
   * 为什么必须同时广播 `v2:volumes`（2026-12-15 空配置实测）：登录前 `/api/volumes` 是 401 ⇒
   * 卷下拉只有「全部卷」且上传按钮禁用；只在设置里保存凭据、不重拉卷列表的话，用户会以为
   * “登录成功但上传坏了”，必须手动刷新页面。`v2:volumes` 由文件页监听并重新 loadVolumes()。
   */
  function afterIdentityChange() {
    document.dispatchEvent(new CustomEvent('v2:identity'));
    document.dispatchEvent(new CustomEvent('v2:volumes'));
    if (window.v2filesView) { window.v2filesView.load(); }
  }

  function saveCreds() {
    var ak = (el('v2-set-ak') || {}).value || '';
    var sk = (el('v2-set-sk') || {}).value || '';
    var id = (el('v2-set-id') || {}).value || '';
    if (!ak.trim() || !sk.trim()) { banner('AccessKey 与 Secret 都必须填写。', 'warn'); return; }
    // v2 SproxySig 的 skey-id 是**必传段**（服务端会用 401 拒绝缺席）：历史上本字段标为
    // “可选”，手动 AK/SK 登录因此必然失败且报错只有 “unauthorized”（2026-12-14 实测）。
    // TOTP 登录会自动回填（session_skey_id），只有手动录入才需要用户提供。
    if (!id.trim()) { banner('Key ID 必填：v2 签名要求 SK 条目 ID（注册响应里的 skey_id；TOTP 登录会自动回填）。', 'warn'); return; }
    var prev = creds.loadCreds(window.sessionStorage);
    try {
      sessionStorage.setItem(creds.KEYS.ak, ak.trim());
      sessionStorage.setItem(creds.KEYS.sk, sk.trim());
      sessionStorage.setItem(creds.KEYS.id, id.trim());
      sessionStorage.setItem('sproxy_last_ak', ak.trim());
    } catch (e) { banner('浏览器拒绝写入会话存储：' + e.message, 'warn'); return; }
    banner('正在校验凭据…');
    return api.json('GET', '/api/files?limit=1')
      .then(function () {
        banner('');
        toast('ok', '凭据已保存并通过校验');
        afterIdentityChange();
        loadTunnel();
      })
      .catch(function (e) {
        // 校验失败回滚，避免留下错误凭据导致全站 401。
        try {
          if (prev) {
            sessionStorage.setItem(creds.KEYS.ak, prev.ak);
            sessionStorage.setItem(creds.KEYS.sk, prev.sk);
            sessionStorage.setItem(creds.KEYS.id, prev.entryID);
          } else {
            sessionStorage.removeItem(creds.KEYS.ak);
            sessionStorage.removeItem(creds.KEYS.sk);
            sessionStorage.removeItem(creds.KEYS.id);
          }
        } catch (ignore) { /* 忽略 */ }
        banner('凭据校验失败，已回滚：' + (e.message || e), 'warn');
      });
  }

  function signOut() {
    try {
      sessionStorage.removeItem(creds.KEYS.ak);
      sessionStorage.removeItem(creds.KEYS.sk);
      sessionStorage.removeItem(creds.KEYS.id);
    } catch (e) { /* 忽略 */ }
    fillCreds();
    banner('已退出（凭据已清除）。');
    toast('ok', '已退出登录');
    afterIdentityChange();
  }

  function totpLogin() {
    var ak = ((el('v2-set-totp-ak') || {}).value || '').trim();
    var code = ((el('v2-set-totp-code') || {}).value || '').trim();
    if (!ak || !code) { banner('请输入 AccessKey/用户名与动态码。', 'warn'); return; }
    if (typeof window.loginTOTPByCore !== 'function') { banner('登录模块未加载，请使用旧版登录。', 'warn'); return; }
    banner('登录中…');
    window.loginTOTPByCore({}, ak, code, 'web')
      .then(function (res) {
        banner('');
        toast('ok', '登录成功（会话到期 ' + (res.sessionExpiresAt || '-') + '）');
        afterIdentityChange();
        fillCreds();
        loadTunnel();
      })
      .catch(function (e) { banner(errText(e, '登录'), 'warn', errTech(e)); });
  }

  function toggleRegister(force) {
    var box = el('v2-register');
    if (!box) { return; }
    var show = force === undefined ? box.hidden : force;
    box.hidden = !show;
    if (show) {
      var o = el('v2-reg-owner');
      if (o) { o.focus(); }
    }
  }

  /** 注册：生成 TOTP 密钥 → 展示 AK/Base32/otpauth + 二维码（复用 qrcode.js）。 */
  function register() {
    if (typeof window.registerTOTPByCore !== 'function') { banner('登录模块未加载', 'warn'); return; }
    var owner = ((el('v2-reg-owner') || {}).value || '').trim();
    var box = el('v2-reg-result');
    if (box) { box.textContent = '生成中…'; }
    banner('');
    return window.registerTOTPByCore({}, owner)
      .then(function (data) {
        if (!box) { return; }
        box.textContent = '';
        var d = data || {};
        var add = function (label, text, mono) {
          var p = document.createElement('div');
          p.className = 'muted';
          p.style.cssText = 'font-size:12px;margin:8px 0 2px';
          p.textContent = label;
          box.appendChild(p);
          var pre = document.createElement('code');
          pre.style.cssText = 'display:block;padding:8px;background:var(--surface-2);border:1px solid var(--border);' +
            'border-radius:6px;font-size:12px;word-break:break-all';
          pre.textContent = text || '—';
          // 一次性凭据（尤其简单模式的 Secret）需要可一键复制：手动拖选 64 位 hex 极易漏字符。
          var copyBtn = document.createElement('button');
          copyBtn.type = 'button';
          copyBtn.className = 'btn btn-ghost btn-sm';
          copyBtn.style.cssText = 'margin:4px 0 8px';
          copyBtn.textContent = (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.t)
            ? window.v2i18n.t('dlg.copy') : '复制';
          copyBtn.addEventListener('click', function () {
            if (typeof window !== 'undefined' && window.v2copy) {
              var okMsg = (window.v2i18n && window.v2i18n.t) ? window.v2i18n.t('dlg.copied') : '已复制';
              window.v2copy.text(text || '', { okMsg: okMsg });
            }
          });
          box.appendChild(pre);
          box.appendChild(copyBtn);
          if (mono) { /* 占位：保持签名一致 */ }
        };
        if (d.admin) {
          var adm = document.createElement('div');
          adm.className = 'banner';
          adm.textContent = '你是首个注册用户，将成为管理员';
          box.appendChild(adm);
        }
        add('AccessKey（请妥善保存）', d.ak);
        // **简单 AK/SK 模式**（默认 force_totp=false）：register 返回 {ak, sk, skey_id}，
        // 没有 base32/otpauth。此前一律按 TOTP 渲染 ⇒ 页面宣称“用动态码登录”并把
        // **只返回一次的 SK 静默丢弃** ⇒ 新账号不可登录（2026-12-14 空配置实测）。
        if (d.sk) {
          add('Secret（只显示这一次，请立即备份）', d.sk);
          add('Key ID（登录必填）', d.skey_id);
          var simpleTip = document.createElement('div');
          simpleTip.className = 'muted';
          simpleTip.style.cssText = 'font-size:12px;margin-top:10px';
          simpleTip.textContent = '简单 AK/SK 模式（服务端未开启 force_totp）：正在自动保存到本浏览器并校验…';
          box.appendChild(simpleTip);
          var akEl = el('v2-set-ak'), skEl = el('v2-set-sk'), idEl = el('v2-set-id');
          if (akEl) { akEl.value = d.ak || ''; }
          if (skEl) { skEl.value = d.sk || ''; }
          if (idEl) { idEl.value = d.skey_id || ''; }
          // 复用唯一保存路径（写入 + 校验 + 失败回滚），不另写一份。
          var saved = saveCreds();
          if (saved && typeof saved.then === 'function') {
            saved.then(function () { simpleTip.textContent = '已自动保存并校验通过；关闭后重新登录需填写 Secret 与 Key ID。'; });
          }
          var akInput = el('v2-set-totp-ak');
          if (akInput && d.ak) { akInput.value = d.ak; }
          return;
        }
        add('TOTP 密钥（Base32，录入 Authenticator）', d.base32_secret);
        var qr = document.createElement('div');
        qr.id = 'v2-reg-qr';
        qr.style.cssText = 'margin-top:10px;display:flex;justify-content:center';
        box.appendChild(qr);
        if (d.otpauth_uri && window.sproxyQR && window.sproxyQR.renderToSVG) {
          qr.innerHTML = window.sproxyQR.renderToSVG(d.otpauth_uri);
        }
        add('otpauth 链接', d.otpauth_uri);
        var tip = document.createElement('div');
        tip.className = 'muted';
        tip.style.cssText = 'font-size:12px;margin-top:10px';
        tip.textContent = '注册完成：用上方密钥在身份验证器添加账号，再用动态码登录。密钥只显示这一次。';
        box.appendChild(tip);
        var akInput = el('v2-set-totp-ak');
        if (akInput && d.ak) { akInput.value = d.ak; }
      })
      .catch(function (e) {
        // 零凭据部署的首个 admin 仅限回环（安全限制）：远程浏览器必须看到**可执行**的下一步，
        // 而不是一句“仅限回环”（2026-12-15 空配置实测：新人完全卡死）。
        if (e && e.status === 403 && /回环|loopback/i.test(e.message || '') &&
            typeof window.renderLoopbackHelpHtml === 'function') {
          if (box) { box.innerHTML = window.renderLoopbackHelpHtml(owner, window.location); }
          banner('首次注册仅限服务器本机完成（见下方指引）', 'warn');
          return;
        }
        if (box) { box.textContent = ''; }
        banner(errText(e, '注册'), 'warn', errTech(e));
      });
  }

  // 编辑态跟踪（唯一实现 v2/dirty-guard.js）：用户改过选择 ⇒ 异步回填**不得**覆盖
  // （否则会静默把 hard 改回 soft）。判据本身与 meta 编辑框 / 配置表单同源。
  var prefsEdits = (typeof window !== 'undefined' && window.v2dirty)
    ? window.v2dirty.track()
    : { mark: function () { prefsDirty = true; }, reset: function () { prefsDirty = false; }, dirty: function () { return prefsDirty; } };
  var prefsDirty = false; // 仅作为 v2dirty 未加载时的退化存储

  // 隧道开关的编辑态跟踪（与删除设置/配置表单/meta 编辑同契约：**有改动才允许保存**）。
  var tunnelEdits = (typeof window !== 'undefined' && window.v2dirty)
    ? window.v2dirty.track()
    : { mark: function () { tunnelDirty = true; }, reset: function () { tunnelDirty = false; }, dirty: function () { return tunnelDirty; } };
  var tunnelDirty = false;

  // 回填判据唯一实现：`v2/dirty-guard.js`（与 meta 编辑框/配置表单同源）。
  var allowPrefill = (typeof window !== 'undefined' && window.v2dirty && window.v2dirty.allowPrefill)
    ? function (dirty, prefilled) { return window.v2dirty.allowPrefill(dirty, { prefilled: prefilled }); }
    : function (dirty, prefilled) { return !dirty && !prefilled; };

  var tpText = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.tp
    : function (tpl) { return String(tpl == null ? '' : tpl); };

  /**
   * 按「有没有改动」启用/禁用保存按钮 —— 与 `files-inspector.syncMetaSave()` **同一契约**。
   *
   * 为什么：恒可点的保存按钮会把「没改」也提交一遍，成功后还弹「已保存」= **虚假反馈**；
   * 且用户无法从界面判断「我到底改没改」（2026-12-13 实测：隧道开关/删除设置两个按钮
   * 在未改动时都是 enabled）。
   */
  function syncSaveByDirty(btn, dirty) {
    if (!btn) { return; }
    btn.disabled = !dirty;
    if (dirty) {
      btn.removeAttribute('title');
      btn.setAttribute('data-dirty', '1');
    } else {
      btn.setAttribute('title', tpText('没有需要保存的修改'));
      btn.removeAttribute('data-dirty');
    }
  }

  // 值基线：按钮启用看「当前值是否偏离基线」，而不是「用户是否碰过控件」——
  // 否则改一下再改回去仍显示「有改动」并按脏保存（点了也只是提交相同值）。
  var tunnelBase = false;
  var prefsBase = { mode: 'soft', skip: false };
  // 「本次打开是否已预填过」：挡住**保存前发出、保存后才回来**的 GET ——
  // 否则保存成功后 dirty 已 reset，迟到的旧值会把界面改回去（实测：服务端 true、界面 false）。
  var tunnelPrefilled = false;
  var prefsPrefilled = false;

  function currentPrefs() {
    var sel = el('v2-set-delete-mode');
    var skip = el('v2-set-skip-confirm');
    return { mode: (sel && sel.value === 'hard') ? 'hard' : 'soft', skip: !!(skip && skip.checked) };
  }
  function prefsChanged() {
    var cur = currentPrefs();
    return cur.mode !== prefsBase.mode || cur.skip !== prefsBase.skip;
  }
  function syncTunnelSave() {
    var cb = el('v2-set-tunnel');
    syncSaveByDirty(el('v2-set-tunnel-save'), !!cb && (!!cb.checked !== tunnelBase));
  }
  function syncPrefsSave() { syncSaveByDirty(el('v2-set-delete-save'), prefsChanged()); }

  /** 读取用户维度页面配置（默认删除方式）。 */
  function loadPrefs() {
    var sel = el('v2-set-delete-mode');
    if (!sel) { return; }
    api.json('GET', '/api/ui/prefs')
      .then(function (body) {
        if (!allowPrefill(prefsEdits.dirty(), prefsPrefilled)) { return; }
        prefsPrefilled = true;
        var del = body && body.prefs && body.prefs['delete'];
        sel.value = (del && del.default_mode === 'hard') ? 'hard' : 'soft';
        var skip = el('v2-set-skip-confirm');
        if (skip) { skip.checked = !!(del && del.skip_confirm); }
        prefsBase = currentPrefs();
        syncPrefsSave();
      })
      .catch(function () {
        if (!allowPrefill(prefsEdits.dirty(), prefsPrefilled)) { return; }
        prefsPrefilled = true;
        sel.value = 'soft';
        var skip = el('v2-set-skip-confirm');
        if (skip) { skip.checked = false; }
        prefsBase = currentPrefs();
        syncPrefsSave();
      });
  }

  /** 保存默认删除方式（破坏性语义：hard 需二次确认）。 */
  function savePrefs() {
    var sel = el('v2-set-delete-mode');
    if (!sel) { return; }
    var mode = sel.value === 'hard' ? 'hard' : 'soft';
    var skipEl = el('v2-set-skip-confirm');
    var skipConfirm = !!(skipEl && skipEl.checked);
    // 返回 Promise：确认框会保持打开并禁用 Ok（避免重复提交），保存失败也能在框内看到。
    var commit = function () { return api.json('PUT', '/api/ui/prefs', {
      body: new TextEncoder().encode(JSON.stringify({
        'delete': { default_mode: mode, skip_confirm: skipConfirm }
      })),
      contentType: 'application/json'
    }).then(function () {
      prefsEdits.reset();
      prefsBase = currentPrefs();
      syncPrefsSave();
      // 让文件页的删除默认值立即跟上（避免刷新才生效）。
      if (window.v2deleteMode && window.v2deleteMode.reload) { void window.v2deleteMode.reload(); }
      if (window.v2toast) {
        window.v2toast('ok', '删除默认方式已保存：' + (mode === 'hard' ? '直接删除' : '软删进回收站') +
          (skipConfirm ? '（已跳过二次确认）' : ''));
      }
    }).catch(function (e) { banner(errText(e, '保存'), 'warn', errTech(e)); }); };
    // 「直接删除」= 关闭安全能力（页面删除不再进回收站）⇒ 必须先确认；软删直接保存。
    if (mode !== 'hard') { return commit(); }
    if (!window.v2confirm) { sel.value = 'soft'; return; }
    window.v2confirm({
      title: '改为直接删除？',
      message: '页面上的删除将不再进回收站，无法恢复。',
      okText: '改为直接删除', danger: true
    }, commit);
  }

  function loadTunnel() {
    var cb = el('v2-set-tunnel');
    if (!cb) { return; }
    api.json('GET', '/api/config')
      .then(function (cfg) {
        if (!allowPrefill(tunnelEdits.dirty(), tunnelPrefilled)) { return; }
        tunnelPrefilled = true;
        cb.checked = !!(cfg && cfg.web_tunnel);
        tunnelBase = cb.checked;
        syncTunnelSave();
      })
      .catch(function () { /* 未授权时保持默认关闭 */ });
  }

  function saveTunnel() {
    var cb = el('v2-set-tunnel');
    if (!cb) { return; }
    return api.json('PUT', '/api/config', {
      body: new TextEncoder().encode(JSON.stringify({ web_tunnel: !!cb.checked })),
      contentType: 'application/json'
    }).then(function () {
      tunnelEdits.reset();
      tunnelBase = !!cb.checked;
      syncTunnelSave();
      toast('ok', '隧道开关已保存');
    })
      .catch(function (e) { banner(errText(e, '保存隧道开关'), 'warn', errTech(e)); });
  }

  function open() {
    var box = el('v2-settings');
    if (!box) { return; }
    box.hidden = false;
    banner('');
    prefsEdits.reset();
    tunnelEdits.reset();
    prefsPrefilled = false;
    tunnelPrefilled = false;
    // 打开时要先读一次（`allowPrefill` 的「prefilled」判据依赖它只在首帧为 false）。
    // 「无改动」由基线比较得出；基线在回填（loadTunnel/loadPrefs）后才设定。
    syncPrefsSave();
    syncTunnelSave();    fillCreds();
    loadTunnel();
    loadPrefs();
    var ak = el('v2-set-ak');
    if (ak) { ak.focus(); }
  }

  /**
   * close 关闭设置面板（`force=true` 跳过未保存检查）。
   *
   * 为什么需要检查（2026-12-07，人工使用体验）：删除默认方式 / 跳过二次确认是**面板内的内存态选择**，
   * 改完没点保存就按 Esc / 点关闭 / 点遮罩 ⇒ 选择**静默丢失**（面板下次打开又显示服务端的旧值）。
   */
  function close(force) {
    var box = el('v2-settings');
    if (!box) { return; }
    if (!force && prefsEdits.dirty() && window.v2confirm) {
      // danger ⇒ 默认焦点在「取消」（#1947），误按回车不会丢改动。
      window.v2confirm({
        title: '放弃未保存的设置修改？',
        message: '删除方式还没保存，关闭面板会丢失这次修改。',
        okText: '放弃修改', danger: true
      }, function () {
        prefsEdits.reset();
        close(true);
      });
      return;
    }
    prefsEdits.reset();
    tunnelEdits.reset();
    box.hidden = true;
  }

  var inited = false;
  function init() {
    if (inited) { return; }
    inited = true;
    var openBtn = el('v2-settings-open');
    if (openBtn) { openBtn.addEventListener('click', open); }
    var closeBtn = el('v2-settings-close'); if (closeBtn) { closeBtn.addEventListener('click', close); }
    var back = el('v2-settings-back'); if (back) { back.addEventListener('click', close); }
    var save = el('v2-set-save');
    if (save) { save.addEventListener('click', inflightGuard(save, saveCreds)); }
    var out = el('v2-set-signout'); if (out) { out.addEventListener('click', signOut); }
    var login = el('v2-set-login'); if (login) { login.addEventListener('click', totpLogin); }
    var tSave = el('v2-set-tunnel-save');
    // afterRestore：guard 恢复按钮态后会把它写回「可点」，必须再同步一次 dirty 契约。
    if (tSave) { tSave.addEventListener('click', inflightGuard(tSave, saveTunnel, { afterRestore: syncTunnelSave })); }
    var rt = el('v2-set-register-toggle'); if (rt) { rt.addEventListener('click', function () { toggleRegister(); }); }
    var rs = el('v2-reg-submit');
    // 注册会**创建凭据**：重复提交等于注册两次（服务端每次都会签发新条目）⇒ 必须防连点。
    if (rs) { rs.addEventListener('click', inflightGuard(rs, register)); }
    var dmSave = el('v2-set-delete-save');
    if (dmSave) { dmSave.addEventListener('click', inflightGuard(dmSave, savePrefs, { afterRestore: syncPrefsSave })); }
    var dmSel = el('v2-set-delete-mode');
    if (dmSel) { dmSel.addEventListener('change', function () { prefsEdits.mark(); syncPrefsSave(); }); }
    // 跳过二次确认复选框同样标脏：否则打开面板时迟到的 GET /api/ui/prefs 会把用户刚勾的选项**改回去**。
    var skipCb = el('v2-set-skip-confirm');
    if (skipCb) { skipCb.addEventListener('change', function () { prefsEdits.mark(); syncPrefsSave(); }); }
    // 隧道开关同样标脏（此前它连父容器都没标：未改动也能点保存 ⇒ 虚假「已保存」）。
    var tcb = el('v2-set-tunnel');
    if (tcb) { tcb.addEventListener('change', function () { tunnelEdits.mark(); syncTunnelSave(); }); }
    // 离开路由时关闭设置面板（与抽屉同一策略：显式导航不弹框打断，但未保存修改要告知）。
    // 此前它和命令面板一样会**留在新页面上**（2026-12-13 实测）。
    var dAway = (typeof window !== 'undefined') ? window.v2dom : null;
    if (dAway && dAway.onRouteAway) {
      dAway.onRouteAway(function () {
        var box = el('v2-settings');
        if (!box || box.hidden) { return; }
        var lost = prefsEdits.dirty() || tunnelEdits.dirty() || prefsChanged();
        close(true);
        if (lost && window.v2toast) {
          window.v2toast('warn', '已关闭设置面板；未保存的修改已丢弃');
        }
      });
    }
    // 只在**面板打开时**响应 Esc（此前无条件调用 close()：焦点/事件语义都含糊）。
    document.addEventListener('keydown', function (e) {
      var box = el('v2-settings');
      if (e.key !== 'Escape' || e.defaultPrevented || !box || box.hidden) { return; }
      // 确认框开着时把 Esc 让给它（它随后自行 preventDefault + close）。
      if (window.v2confirm && window.v2confirm.isOpen && window.v2confirm.isOpen()) { return; }
      close();
    });
  }

  window.v2settings = { init: init, open: open, close: close };
  init();
})();
