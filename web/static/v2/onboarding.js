// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 首次使用引导（onboarding）：
// - 未登录/零凭据：文件页展示欢迎配置卡；
// - 首次登录的 fresh workspace：自动打开向导弹层（身份 → 存储 → 首个文件 → 可选缓存池）；
// - 完成状态始终由现有管理 API 推导，本地仅保存「是否已关闭/已跳过/已提示验证」偏好。
//
// 依赖既有能力（不重复实现）：
//   credentials-flow.js（保存/校验/TOTP/注册结果一次性展示）、login.js（registerTOTPByCore、
//   renderLoopbackHelpHtml）、volumes-console.js（openCreateSecret/openCreateVolume）、
//   error-text.js、banner.js、copy.js、i18n.js、latest.js、dom.js、files-view.js。
'use strict';

(function () {
  var KEY_PREFIX = 'sproxy_v2_onboarding_v1:';
  var VOL_KEY = 'sproxy_v2_volume';

  // ---- 纯函数（Node 单测可直接 require） ----

  function defaultPrefs() {
    return { seen: false, dismissedAt: 0, completedAt: 0, pendingVerify: false, skipped: { verify: false, cache: false } };
  }

  /** normalizePrefs 容忍损坏 JSON / 缺失字段，输出完整形状（未知字段丢弃）。 */
  function normalizePrefs(raw) {
    var out = defaultPrefs();
    if (!raw || typeof raw !== 'object') { return out; }
    out.seen = raw.seen === true;
    out.dismissedAt = (typeof raw.dismissedAt === 'number' && raw.dismissedAt > 0) ? raw.dismissedAt : 0;
    out.completedAt = (typeof raw.completedAt === 'number' && raw.completedAt > 0) ? raw.completedAt : 0;
    out.pendingVerify = raw.pendingVerify === true;
    var sk = (raw.skipped && typeof raw.skipped === 'object') ? raw.skipped : {};
    out.skipped = { verify: sk.verify === true, cache: sk.cache === true };
    return out;
  }

  function storageKey(identity) {
    return KEY_PREFIX + encodeURIComponent(String(identity || 'anonymous'));
  }

  function readPrefs(storage, identity) {
    if (!storage) { return defaultPrefs(); }
    try {
      var text = storage.getItem(storageKey(identity));
      if (!text) { return defaultPrefs(); }
      return normalizePrefs(JSON.parse(text));
    } catch (e) {
      return defaultPrefs();
    }
  }

  /** writePrefs 合并补丁并写回；skipped 为对象时按 key 合并（不清掉既有跳过标记）。 */
  function writePrefs(storage, identity, patch) {
    var cur = defaultPrefs();
    if (storage) {
      try {
        var text = storage.getItem(storageKey(identity));
        if (text) { cur = normalizePrefs(JSON.parse(text)); }
      } catch (e) { cur = defaultPrefs(); }
    }
    var p = patch || {};
    if (typeof p.seen === 'boolean') { cur.seen = p.seen; }
    if (typeof p.dismissedAt === 'number') { cur.dismissedAt = p.dismissedAt; }
    if (typeof p.completedAt === 'number') { cur.completedAt = p.completedAt; }
    if (typeof p.pendingVerify === 'boolean') { cur.pendingVerify = p.pendingVerify; }
    if (p.skipped && typeof p.skipped === 'object') {
      if (typeof p.skipped.verify === 'boolean') { cur.skipped.verify = p.skipped.verify; }
      if (typeof p.skipped.cache === 'boolean') { cur.skipped.cache = p.skipped.cache; }
    }
    if (storage) {
      try { storage.setItem(storageKey(identity), JSON.stringify(cur)); } catch (e) { /* 隐私模式忽略 */ }
    }
    return cur;
  }

  /**
   * isFreshWorkspace 判定「刚起步的工作区」：无文件、无用户卷、无 secret、无缓存池、
   * 配置卷 <= 2（默认部署的 default + 可选 mykeys）。已有自定义卷的部署视为老用户，不自动弹。
   */
  function isFreshWorkspace(s) {
    if (!s || !s.authenticated) { return false; }
    if (s.hasAnyFile) { return false; }
    if ((s.userVolumeCount || 0) > 0) { return false; }
    if ((s.secretCount || 0) > 0) { return false; }
    if ((s.cachePoolCount || 0) > 0) { return false; }
    if ((s.configuredVolumeCount || 0) > 2) { return false; }
    return !!s.hasDefaultVolume;
  }

  /** computeSteps 返回步骤状态（required 的完成数决定总进度；optional 不计入必做）。 */
  function computeSteps(s, p) {
    var st = s || {};
    var prefs = normalizePrefs(p);
    var auth = !!st.authenticated;
    return [
      { key: 'identity', required: true, done: auth },
      { key: 'storage', required: true, done: auth && !!st.hasDefaultVolume },
      { key: 'verify', required: true, done: auth && (!!st.hasAnyFile || prefs.skipped.verify) },
      { key: 'cache', required: false, done: auth && ((st.cachePoolCount || 0) > 0 || prefs.skipped.cache) }
    ];
  }

  function progressCounts(steps) {
    var out = { requiredDone: 0, requiredTotal: 0, optionalDone: 0, optionalTotal: 0 };
    (steps || []).forEach(function (step) {
      if (!step) { return; }
      if (step.required) {
        out.requiredTotal += 1;
        if (step.done) { out.requiredDone += 1; }
      } else {
        out.optionalTotal += 1;
        if (step.done) { out.optionalDone += 1; }
      }
    });
    return out;
  }

  function allRequiredDone(steps) {
    return (steps || []).every(function (step) { return !step || !step.required || step.done; });
  }

  /** nextPendingStep 返回下一个未完成的必做步骤；全部完成返回 'done'（可选缓存不阻塞）。 */
  function nextPendingStep(steps, s) {
    if (!s || !s.authenticated) { return 'identity'; }
    var order = ['identity', 'storage', 'verify'];
    for (var i = 0; i < order.length; i++) {
      var found = null;
      (steps || []).forEach(function (step) { if (step && step.key === order[i]) { found = step; } });
      if (found && !found.done) { return found.key; }
    }
    return 'done';
  }

  /** defaultStep 是进入向导时的默认落点：未传文件时先展示「准备存储」说明（含可选加密卷）。 */
  function defaultStep(st, prefsIn) {
    var p = normalizePrefs(prefsIn);
    if (!st || !st.authenticated) { return 'identity'; }
    if (!st.hasAnyFile && !p.skipped.verify && !p.completedAt) { return 'storage'; }
    return nextPendingStep(computeSteps(st, p), st);
  }

  /** shouldAutoOpen：仅「fresh workspace + 本浏览器未见过/未关闭/未完成」自动弹出。 */
  function shouldAutoOpen(s, p) {
    if (!isFreshWorkspace(s)) { return false; }
    var prefs = normalizePrefs(p);
    return !prefs.seen && !prefs.dismissedAt && !prefs.completedAt;
  }

  function maskAk(ak) {
    var s = String(ak || '');
    if (!s) { return '—'; }
    if (s.length <= 10) { return s.slice(0, 3) + '…'; }
    return s.slice(0, 8) + '…' + s.slice(-4);
  }

  function initialGuideState() {
    return {
      authStatus: 'boot', authenticated: false, error: null,
      volumes: [], hasDefaultVolume: false, configuredVolumeCount: 0,
      userVolumeCount: 0, secretCount: 0, cachePoolCount: 0,
      hasAnyFile: false, canManagePools: false
    };
  }

  var CORE = {
    KEY_PREFIX: KEY_PREFIX,
    defaultPrefs: defaultPrefs,
    normalizePrefs: normalizePrefs,
    storageKey: storageKey,
    readPrefs: readPrefs,
    writePrefs: writePrefs,
    isFreshWorkspace: isFreshWorkspace,
    computeSteps: computeSteps,
    progressCounts: progressCounts,
    allRequiredDone: allRequiredDone,
    nextPendingStep: nextPendingStep,
    defaultStep: defaultStep,
    shouldAutoOpen: shouldAutoOpen,
    maskAk: maskAk
  };

  if (typeof window === 'undefined') {
    // Node（require）下不初始化 DOM；纯函数通过 module.exports 导出。
    if (typeof module !== 'undefined' && module.exports) { module.exports = CORE; }
    return;
  }

  // ---- 浏览器 DOM 控制器 ----

  var api = window.v2api;
  var creds = window.sharedCreds;
  var flow = window.v2credflow;

  function domRef() {
    return (typeof window !== 'undefined' && window.v2dom) ? window.v2dom : null;
  }
  var el = function (id) {
    var d = domRef();
    return (d && d.el) ? d.el(id) : document.getElementById(id);
  };
  var TP = function (tpl, params) {
    var d = domRef();
    if (d && d.tp) { return d.tp(tpl, params); }
    var out = String(tpl == null ? '' : tpl);
    Object.keys(params || {}).forEach(function (k) { out = out.split('{{' + k + '}}').join(String(params[k])); });
    return out;
  };
  var T = function (text) {
    if (window.v2i18n && window.v2i18n.tp) { return window.v2i18n.tp(text); }
    return (window.v2i18n && window.v2i18n.text) ? window.v2i18n.text(text) : text;
  };
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) {
    return (e && e.message) || '';
  };
  var toast = function (kind, text) { if (window.v2toast) { window.v2toast(kind, text); } };
  var onbBanner = function (text, kind, tech) {
    if (window.v2banner) { window.v2banner.writeById('v2-onboarding-state', text, kind, tech); }
  };
  var latestToken = function () {
    return (window.v2latest && window.v2latest.track)
      ? window.v2latest.track('onboarding')
      : { stale: function () { return false; } };
  };
  var inflightGuard = function (btn, fn) {
    var d = domRef();
    return (d && d.inflightGuard) ? d.inflightGuard(btn, fn) : fn();
  };

  var STEP_LABELS = {
    identity: '登录与身份',
    storage: '准备存储',
    verify: '上传第一个文件',
    cache: '远程卷本地缓存'
  };

  var state = initialGuideState();
  var prefs = defaultPrefs();
  var identityKey = '';
  var prefsLoadedForKey = '';
  var modalOpen = false;
  var currentStep = 'identity';
  var authTab = 'login';
  var freshBeforeFile = false;
  var pendingTotpAk = '';
  // 一次性注册结果（简单 AK/SK 或 TOTP 密钥）不能只存在 DOM：切语言/卷刷新/身份刷新会
  // 触发整页 render()，必须从状态重建，直到用户显式继续或关闭。
  var pendingRegResult = null;
  var pendingRegSaved = false;
  var pendingRegHelpOwner = '';
  var inited = false;

  function clearPendingRegistration() {
    pendingRegResult = null;
    pendingRegSaved = false;
    pendingRegHelpOwner = '';
  }

  function settingsVisible() {
    var s = el('v2-settings');
    return !!(s && !s.hidden);
  }

  function modalEl() { return el('v2-onboarding'); }
  function backEl() { return el('v2-onboarding-back'); }
  function bodyEl() { return el('v2-onboarding-body'); }

  function mk(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) { n.className = cls; }
    if (text != null) { n.textContent = text; }
    return n;
  }

  function mkBtn(id, label, primary) {
    var b = document.createElement('button');
    b.type = 'button';
    if (id) { b.id = id; }
    b.className = 'btn' + (primary ? ' btn-primary' : '');
    b.textContent = label;
    return b;
  }

  function mkField(labelText, ctl) {
    var lab = mk('label', 'onb-field');
    var shown = T(labelText);
    var span = mk('span', '', shown);
    lab.appendChild(span);
    lab.appendChild(ctl);
    if (!ctl.id) { ctl.id = 'v2-onb-f-' + Math.random().toString(36).slice(2, 8); }
    ctl.setAttribute('aria-label', shown);
    return lab;
  }

  function mkInput(id, type, autocomplete) {
    var i = document.createElement('input');
    i.id = id;
    i.type = type || 'text';
    i.setAttribute('aria-label', T('输入'));
    if (autocomplete) { i.autocomplete = autocomplete; }
    return i;
  }

  function heading(text) {
    var h = mk('h4', 'card-title', text);
    h.id = 'v2-onb-step-title';
    h.tabIndex = -1;
    return h;
  }

  function paragraph(text) {
    var p = mk('p', 'muted', text);
    p.style.cssText = 'margin:0;font-size:12.5px;line-height:1.5';
    return p;
  }

  function actionsBar() {
    var bar = mk('div', 'toolbar');
    bar.style.cssText = 'margin-top:4px;flex-wrap:wrap';
    return bar;
  }

  function focusStepHeading() {
    var h = el('v2-onb-step-title');
    if (h && h.focus) { try { h.focus(); } catch (e) { /* 忽略 */ } }
  }

  function safeLocalStorage() {
    try { return window.localStorage; } catch (e) { return null; }
  }

  function currentCreds() {
    return creds ? creds.loadCreds(window.sessionStorage) : null;
  }

  function applyPrefsForIdentity() {
    var c = currentCreds();
    identityKey = c && c.ak ? c.ak : '';
    if (state.authenticated && identityKey && prefsLoadedForKey !== identityKey) {
      prefs = readPrefs(safeLocalStorage(), identityKey);
      prefsLoadedForKey = identityKey;
    }
    if (!state.authenticated) {
      prefs = defaultPrefs();
      prefsLoadedForKey = '';
    }
  }

  function persistPrefs(patch) {
    if (!identityKey) { return prefs; }
    prefs = writePrefs(safeLocalStorage(), identityKey, patch);
    return prefs;
  }

  // 只用于调试/测试辅助？不暴露内部可变状态；通过导出方法读取。
  function sanitizeSecrets(body) {
    var list = body && body.secrets;
    if (!Array.isArray(list)) { return []; }
    return list.map(function (s) { return (typeof s === 'string') ? s : ((s && s.name) || ''); }).filter(Boolean);
  }

  function parseVolumeList(body) {
    var arr = body && body.volumes;
    if (!Array.isArray(arr)) { return []; }
    return arr.filter(Boolean).map(function (v) { return { name: v.name || '', type: v.type || '' }; }).filter(function (v) { return !!v.name; });
  }

  function fetchState() {
    var tok = latestToken();
    return api.json('GET', '/api/volumes').then(function (volBody) {
      if (tok.stale()) { return null; }
      var vols = parseVolumeList(volBody);
      var rest = [
        api.json('GET', '/api/volumes/user').catch(function () { return { volumes: [] }; }),
        api.json('GET', '/api/secrets').catch(function () { return { secrets: [] }; }),
        api.json('GET', '/api/cache/pools').catch(function () { return { pools: [], can_manage: false }; }),
        api.json('GET', '/api/files?limit=1').catch(function () { return { files: [] }; })
      ];
      return Promise.all(rest).then(function (res) {
        if (tok.stale()) { return null; }
        var userVols = parseVolumeList(res[0]);
        var userNames = {};
        userVols.forEach(function (v) { userNames[v.name] = true; });
        var configured = vols.filter(function (v) { return !userNames[v.name]; }).length;
        var secrets = sanitizeSecrets(res[1]);
        var pools = (res[2] && Array.isArray(res[2].pools)) ? res[2].pools : [];
        var filesBody = res[3] || {};
        var fileCount = (Array.isArray(filesBody.files) ? filesBody.files.length : 0);
        if (!fileCount && typeof filesBody.total === 'number') { fileCount = filesBody.total; }
        var st = initialGuideState();
        st.authStatus = 'ok';
        st.authenticated = true;
        st.volumes = vols;
        st.hasDefaultVolume = vols.some(function (v) { return v.name === 'default'; });
        st.configuredVolumeCount = configured;
        st.userVolumeCount = userVols.length;
        st.secretCount = secrets.length;
        st.cachePoolCount = pools.length;
        st.hasAnyFile = fileCount > 0;
        st.canManagePools = !!(res[2] && res[2].can_manage);
        return st;
      });
    }).catch(function (e) {
      if (tok.stale()) { return null; }
      var st = initialGuideState();
      st.authStatus = (e && e.status === 401) ? 'unauthorized' : 'error';
      st.error = e;
      return st;
    });
  }

  function applyState(st, opts) {
    if (!st) { return; }
    var o = opts || {};
    var wasAuthenticated = state.authenticated;
    var oldHasFile = state.hasAnyFile;
    state = {
      authStatus: st.authStatus,
      authenticated: !!st.authenticated,
      error: st.error || null,
      volumes: st.volumes || [],
      hasDefaultVolume: !!st.hasDefaultVolume,
      configuredVolumeCount: st.configuredVolumeCount || 0,
      userVolumeCount: st.userVolumeCount || 0,
      secretCount: st.secretCount || 0,
      cachePoolCount: st.cachePoolCount || 0,
      hasAnyFile: !!st.hasAnyFile,
      canManagePools: !!st.canManagePools
    };
    if (state.authenticated) {
      if (isFreshWorkspace(state)) { freshBeforeFile = true; }
      if (state.hasAnyFile && !oldHasFile) { freshBeforeFile = freshBeforeFile || false; }
    } else {
      freshBeforeFile = false;
      // 一次性 TOTP 注册结果展示期间（pendingRegResult）不得因未登录状态刷新清掉 AK，
      // 否则重渲染后「下一步：动态码登录」按钮消失。
      if (!pendingRegResult) { pendingTotpAk = ''; }
    }
    applyPrefsForIdentity();
    if (state.authStatus === 'unauthorized' && modalOpen && wasAuthenticated && !o.quietBanner) {
      onbBanner('凭据已失效，请重新登录。', 'warn');
    }
    updateWelcomeChrome();
    updateEntryControls();
    if (modalOpen && !o.silent) { render(); }
    // 仅真实凭据会话自动弹：匿名 loopback 开发/E2E 模式没有凭据，不应被引导遮挡页面；
    // 设置面板打开时不抢焦点（否则会盖住设置面板里只显示一次的注册 Secret）。
    if (!modalOpen && !o.noAuto && identityKey && !settingsVisible() && shouldAutoOpen(state, prefs)) {
      open({ step: defaultStep(state, prefs), auto: true });
    }
  }

  function refreshState(opts) {
    return fetchState().then(function (st) {
      applyState(st, opts);
      return state;
    });
  }

  function updateWelcomeChrome() {
    var welcome = el('v2-onboarding-welcome');
    var card = el('v2-files-card');
    var showWelcome = state.authStatus === 'unauthorized' && !state.authenticated;
    if (welcome) { welcome.hidden = !showWelcome; }
    if (card) { card.hidden = showWelcome; }
  }

  function updateEntryControls() {
    var openBtn = el('v2-onboarding-open');
    if (openBtn) {
      var canReopen = !!identityKey && state.authenticated && !prefs.completedAt && state.hasDefaultVolume &&
        !state.hasAnyFile && !prefs.skipped.verify &&
        (prefs.seen || prefs.dismissedAt || isFreshWorkspace(state));
      openBtn.hidden = !canReopen;
    }
    var hint = el('v2-onboarding-verify-hint');
    if (hint) {
      hint.hidden = !(!!identityKey && state.authenticated && prefs.pendingVerify && !prefs.completedAt && !state.hasAnyFile);
    }
  }

  function renderSteps(steps) {
    var nav = el('v2-onboarding-steps');
    if (!nav) { return; }
    nav.textContent = '';
    steps.forEach(function (step) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'onb-step' + (step.done ? ' is-done' : '');
      b.id = 'v2-onb-step-' + step.key;
      b.setAttribute('data-onb-step', step.key);
      if (currentStep === step.key) { b.setAttribute('aria-current', 'step'); }
      var reach = state.authenticated || step.key === 'identity';
      b.disabled = !reach;
      var mark = step.done ? '✓' : (currentStep === step.key ? '●' : '○');
      var label = T(STEP_LABELS[step.key] || step.key);
      b.textContent = mark + ' ' + (step.required ? label : TP('{{label}}（可选）', { label: label }));
      b.addEventListener('click', function () {
        if (!reach) { return; }
        currentStep = step.key;
        onbBanner('');
        render();
        focusStepHeading();
      });
      nav.appendChild(b);
    });
  }

  function render() {
    var modal = modalEl();
    if (!modal || !modalOpen) { return; }
    var steps = computeSteps(state, prefs);
    if (!state.authenticated && currentStep !== 'identity') { currentStep = 'identity'; }
    var counts = progressCounts(steps);
    var prog = el('v2-onboarding-progress');
    if (prog) {
      prog.textContent = TP('必做 {{r}}/{{rt}} · 可选 {{o}}/{{ot}}', {
        r: counts.requiredDone, rt: counts.requiredTotal, o: counts.optionalDone, ot: counts.optionalTotal
      });
    }
    renderSteps(steps);
    var body = bodyEl();
    if (!body) { return; }
    body.textContent = '';
    if (currentStep === 'identity') { renderIdentity(body); return; }
    if (currentStep === 'storage') { renderStorage(body); return; }
    if (currentStep === 'verify') { renderVerify(body); return; }
    if (currentStep === 'cache') { renderCache(body); return; }
    renderDone(body);
  }

  function fillLoginFieldsFromData(data) {
    var ak = el('v2-onb-login-ak');
    var sk = el('v2-onb-login-sk');
    var id = el('v2-onb-login-id');
    if (ak) { ak.value = data.ak || ''; }
    if (sk) { sk.value = data.sk || ''; }
    if (id) { id.value = data.skey_id || ''; }
  }

  function afterAuthSuccess() {
    clearPendingRegistration();
    return refreshState({ noAuto: true, silent: true }).then(function () {
      pendingTotpAk = '';
      authTab = 'login';
      onbBanner('');
      currentStep = defaultStep(state, prefs);
      render();
      focusStepHeading();
    });
  }

  function appendCopyButtonsForContent(box) {
    if (!box || !window.v2copy) { return; }
    Array.prototype.forEach.call(box.querySelectorAll('code'), function (code) {
      var text = code.textContent || '';
      if (!text.trim()) { return; }
      var b = mkBtn('', T('复制'), false);
      b.className = 'btn btn-ghost btn-sm';
      b.style.cssText = 'margin:2px 0 8px';
      b.addEventListener('click', function () {
        window.v2copy.text(text, { okMsg: T('已复制') });
      });
      if (code.parentNode) { code.parentNode.insertBefore(b, code.nextSibling); }
    });
  }

  function renderIdentity(body) {
    body.appendChild(heading(T('登录与身份')));
    if (pendingRegResult) { authTab = 'register'; }
    if (state.authenticated && !pendingRegResult) {
      body.appendChild(paragraph(T('当前会话已通过校验。')));
      body.appendChild(paragraph(TP('当前身份：{{ak}}', { ak: maskAk(identityKey) })));
      var bar0 = actionsBar();
      var cont = mkBtn('v2-onb-identity-continue', T('继续'), true);
      cont.addEventListener('click', function () {
        onbBanner('');
        currentStep = defaultStep(state, prefs);
        render();
        focusStepHeading();
      });
      bar0.appendChild(cont);
      var switchBtn = mkBtn('v2-onb-identity-switch', T('切换凭据'), false);
      switchBtn.addEventListener('click', function () {
        if (window.v2settings && window.v2settings.open) { window.v2settings.open(); }
      });
      bar0.appendChild(switchBtn);
      body.appendChild(bar0);
      return;
    }

    body.appendChild(paragraph(T('请登录已有账号，或首次注册管理员。首次管理员注册仅限服务器本机回环完成。')));
    var tabs = mk('div', 'toolbar');
    tabs.style.cssText = 'gap:8px;margin:2px 0 4px';
    var tabLogin = mkBtn('v2-onb-tab-login', T('登录'), false);
    tabLogin.setAttribute('aria-pressed', authTab === 'login' ? 'true' : 'false');
    if (authTab === 'login') { tabLogin.className = 'btn btn-primary'; }
    tabLogin.addEventListener('click', function () { authTab = 'login'; onbBanner(''); render(); });
    var tabReg = mkBtn('v2-onb-tab-register', T('首次注册'), false);
    tabReg.setAttribute('aria-pressed', authTab === 'register' ? 'true' : 'false');
    if (authTab === 'register') { tabReg.className = 'btn btn-primary'; }
    tabReg.addEventListener('click', function () { authTab = 'register'; onbBanner(''); render(); });
    tabs.appendChild(tabLogin);
    tabs.appendChild(tabReg);
    body.appendChild(tabs);

    if (authTab === 'register') { renderRegisterForm(body); return; }

    body.appendChild(mk('div', 'card-title', T('AccessKey / Secret 登录')));
    var grid = mk('div', 'onb-form-grid');
    var ak = mkInput('v2-onb-login-ak', 'text', 'off');
    var sk = mkInput('v2-onb-login-sk', 'password', 'off');
    var id = mkInput('v2-onb-login-id', 'text', 'off');
    if (state.authStatus === 'unauthorized' && identityKey) { /* 预填上次 AK 便于重登 */ ak.value = identityKey; }
    grid.appendChild(mkField('AccessKey', ak));
    grid.appendChild(mkField('Secret', sk));
    grid.appendChild(mkField('Key ID（必填）', id));
    body.appendChild(grid);
    var bar1 = actionsBar();
    var loginBtn = mkBtn('v2-onb-login', T('登录并继续'), true);
    loginBtn.addEventListener('click', inflightGuard(loginBtn, function () {
      if (!flow) { onbBanner(T('凭据流程未加载，请刷新页面重试。'), 'warn'); return Promise.resolve(false); }
      return flow.saveCreds(ak.value, sk.value, id.value, { banner: onbBanner }).then(function (ok) {
        if (ok) { return afterAuthSuccess(); }
        return null;
      });
    }));
    bar1.appendChild(loginBtn);
    body.appendChild(bar1);

    body.appendChild(mk('div', 'card-title', T('TOTP 动态码登录')));
    var grid2 = mk('div', 'onb-form-grid');
    var tak = mkInput('v2-onb-totp-ak', 'text', 'off');
    var code = mkInput('v2-onb-totp-code', 'text', 'one-time-code');
    code.inputMode = 'numeric';
    if (pendingTotpAk) { tak.value = pendingTotpAk; }
    grid2.appendChild(mkField('AccessKey 或用户名', tak));
    grid2.appendChild(mkField('动态码', code));
    body.appendChild(grid2);
    var bar2 = actionsBar();
    var totpBtn = mkBtn('v2-onb-totp-login', T('动态码登录'), false);
    totpBtn.addEventListener('click', inflightGuard(totpBtn, function () {
      if (!flow) { onbBanner(T('凭据流程未加载，请刷新页面重试。'), 'warn'); return Promise.resolve(null); }
      return flow.totpLogin(tak.value, code.value, { banner: onbBanner }).then(function (res) {
        if (res) { return afterAuthSuccess(); }
        return null;
      });
    }));
    bar2.appendChild(totpBtn);
    body.appendChild(bar2);
  }

  function renderRegisterForm(body) {
    body.appendChild(mk('div', 'card-title', T('注册（获取登录凭据）')));
    var grid = mk('div', 'onb-form-grid');
    var owner = mkInput('v2-onb-reg-owner', 'text', 'off');
    owner.placeholder = T('留空 = 自动生成');
    grid.appendChild(mkField('用户名 / AccessKey（可选）', owner));
    body.appendChild(grid);
    var bar = actionsBar();
    var regBtn = mkBtn('v2-onb-register', T('注册并获取凭据'), true);
    regBtn.addEventListener('click', inflightGuard(regBtn, function () {
      if (typeof window.registerTOTPByCore !== 'function') {
        onbBanner(T('登录模块未加载，请刷新页面重试。'), 'warn');
        return Promise.resolve(null);
      }
      var result = el('v2-onb-reg-result');
      clearPendingRegistration();
      if (result) { result.textContent = T('生成中…'); }
      onbBanner('');
      return window.registerTOTPByCore({}, (owner.value || '').trim()).then(function (data) {
        if (!result || !flow) { return null; }
        return flow.renderRegisterResult(result, data, {
          qrId: 'v2-onb-reg-qr',
          onSimple: function (d) {
            pendingRegResult = d;
            pendingRegSaved = false;
            pendingRegHelpOwner = '';
            fillLoginFieldsFromData(d);
            var tak = el('v2-onb-totp-ak');
            if (tak && d.ak) { tak.value = d.ak; }
            return flow.saveCreds(d.ak, d.sk, d.skey_id, { banner: onbBanner }).then(function (ok) {
              if (ok) {
                pendingRegSaved = true;
                state.authenticated = true;
                state.authStatus = 'ok';
                identityKey = d.ak || identityKey;
                if (identityKey && prefsLoadedForKey !== identityKey) {
                  prefs = readPrefs(safeLocalStorage(), identityKey);
                  prefsLoadedForKey = identityKey;
                }
                pendingTotpAk = d.ak || '';
                addRegisterContinueButton();
                // 自动保存完成后更新提示文案（保持一次性结果仍可见）。
                if (modalOpen && pendingRegResult === d) { render(); }
              }
              return ok;
            });
          },
          onTotp: function (d) {
            pendingRegResult = d;
            pendingRegSaved = true;
            pendingRegHelpOwner = '';
            pendingTotpAk = d.ak || '';
            addRegisterContinueButton();
          }
        });
      }).catch(function (e) {
        if (flow && flow.isLoopbackError(e) && typeof window.renderLoopbackHelpHtml === 'function') {
          pendingRegResult = null;
          pendingRegSaved = false;
          pendingRegHelpOwner = (owner.value || '').trim();
          if (result) {
            result.innerHTML = window.renderLoopbackHelpHtml(pendingRegHelpOwner, window.location);
            appendCopyButtonsForContent(result);
          }
          onbBanner('首次注册仅限服务器本机完成（见下方指引）', 'warn');
          return null;
        }
        clearPendingRegistration();
        if (result) { result.textContent = ''; }
        onbBanner(errText(e, '注册'), 'warn', errTech(e));
        return null;
      });
    }));
    bar.appendChild(regBtn);
    body.appendChild(bar);
    var resultBox = mk('div', '');
    resultBox.id = 'v2-onb-reg-result';
    body.appendChild(resultBox);
    if (pendingRegResult && flow) {
      flow.renderRegisterResult(resultBox, pendingRegResult, {
        qrId: 'v2-onb-reg-qr', silent: true, saved: pendingRegSaved
      });
    } else if (pendingRegHelpOwner && typeof window.renderLoopbackHelpHtml === 'function') {
      resultBox.innerHTML = window.renderLoopbackHelpHtml(pendingRegHelpOwner, window.location);
      appendCopyButtonsForContent(resultBox);
      onbBanner('首次注册仅限服务器本机完成（见下方指引）', 'warn');
    }
    if (pendingTotpAk) { addRegisterContinueButton(); }
  }

  function addRegisterContinueButton() {
    if (el('v2-onb-reg-continue')) { return; }
    var body = bodyEl();
    if (!body) { return; }
    var bar = actionsBar();
    bar.id = 'v2-onb-reg-continue-bar';
    var b = mkBtn('v2-onb-reg-continue', T(state.authenticated ? '我已备份，继续' : '下一步：动态码登录'), true);
    b.addEventListener('click', function () {
      // TOTP 模式：尚未登录 ⇒ 切到登录页，用已注册的 AK 输入动态码登录。
      if (!state.authenticated) {
        clearPendingRegistration();
        authTab = 'login';
        onbBanner('');
        render();
        var tak = el('v2-onb-totp-ak');
        if (tak) { tak.focus(); }
        return;
      }
      afterAuthSuccess();
    });
    bar.appendChild(b);
    body.appendChild(bar);
  }

  function openExternalVolumesModalCb() {
    return function () {
      return refreshState({ noAuto: true, silent: true }).then(function () {
        if (modalOpen) { render(); }
      });
    };
  }

  function renderStorage(body) {
    if (!state.authenticated) {
      body.appendChild(heading(T('准备存储')));
      body.appendChild(paragraph(T('请先完成登录与身份。')));
      return;
    }
    body.appendChild(heading(T('准备存储')));
    if (state.hasDefaultVolume) {
      body.appendChild(paragraph(T('默认卷 default 已就绪，可直接保存文件；无需额外配置即可继续。')));
    } else {
      body.appendChild(paragraph(T('未检测到默认卷 default，请到卷管理检查配置后重试。')));
    }
    body.appendChild(paragraph(TP('当前可用卷：{{n}} 个', { n: state.volumes.length })));
    var volLine = mk('p', 'muted', state.volumes.map(function (v) { return v.name; }).join(', '));
    volLine.style.cssText = 'margin:0;font-size:12px;overflow-wrap:anywhere';
    body.appendChild(volLine);

    body.appendChild(mk('div', 'card-title', T('可选：加密保存重要文件')));
    body.appendChild(paragraph(T('可创建密钥与加密卷；也可以先跳过，直接使用默认卷。')));
    body.appendChild(paragraph(TP('已有密钥 {{s}} 个 · 用户卷 {{v}} 个', { s: state.secretCount, v: state.userVolumeCount })));
    var optBar = actionsBar();
    var secBtn = mkBtn('v2-onb-create-secret', T('创建密钥（可选）'), false);
    secBtn.addEventListener('click', function () {
      if (window.v2volumes && window.v2volumes.openCreateSecret) {
        window.v2volumes.openCreateSecret({ onCreated: openExternalVolumesModalCb() });
      }
    });
    optBar.appendChild(secBtn);
    var volBtn = mkBtn('v2-onb-create-volume', T('创建加密卷（可选）'), false);
    volBtn.addEventListener('click', function () {
      if (window.v2volumes && window.v2volumes.openCreateVolume) {
        window.v2volumes.openCreateVolume({ type: 'secretdata', target: 'default/', onCreated: openExternalVolumesModalCb() });
      }
    });
    optBar.appendChild(volBtn);
    body.appendChild(optBar);

    var bar = actionsBar();
    var cont = mkBtn('v2-onb-storage-continue', T('继续'), true);
    cont.disabled = !state.hasDefaultVolume;
    cont.addEventListener('click', function () {
      onbBanner('');
      currentStep = 'verify';
      render();
      focusStepHeading();
    });
    bar.appendChild(cont);
    var manage = mkBtn('v2-onb-storage-manage', T('管理全部卷'), false);
    manage.addEventListener('click', function () { goRoute('volumes'); });
    bar.appendChild(manage);
    body.appendChild(bar);
  }

  function renderVerify(body) {
    if (!state.authenticated) {
      body.appendChild(heading(T('上传第一个文件')));
      body.appendChild(paragraph(T('请先完成登录与身份。')));
      return;
    }
    body.appendChild(heading(T('上传第一个文件')));
    if (state.hasAnyFile) {
      body.appendChild(paragraph(T('检测到已有文件，验证步骤已完成。')));
      var barDone = actionsBar();
      var cont = mkBtn('v2-onb-verify-continue', T('继续'), true);
      cont.addEventListener('click', function () {
        currentStep = 'done';
        render();
        focusStepHeading();
      });
      barDone.appendChild(cont);
      body.appendChild(barDone);
      return;
    }
    body.appendChild(paragraph(T('选择要上传到的卷，然后去文件页上传任意一个文件即可完成引导。')));
    var grid = mk('div', 'onb-form-grid');
    var sel = document.createElement('select');
    sel.id = 'v2-onb-verify-volume';
    sel.setAttribute('aria-label', T('上传目标卷'));
    state.volumes.forEach(function (v) {
      var opt = document.createElement('option');
      opt.value = v.name;
      opt.textContent = v.name;
      sel.appendChild(opt);
    });
    if (state.volumes.some(function (v) { return v.name === 'default'; })) { sel.value = 'default'; }
    grid.appendChild(mkField('上传目标卷', sel));
    body.appendChild(grid);

    var bar = actionsBar();
    var goBtn = mkBtn('v2-onb-go-upload', T('去文件页上传'), true);
    goBtn.disabled = !state.volumes.length;
    goBtn.addEventListener('click', function () {
      var vol = sel.value || 'default';
      try { localStorage.setItem(VOL_KEY, vol); } catch (e) { /* 忽略 */ }
      persistPrefs({ seen: true, dismissedAt: Date.now(), pendingVerify: true });
      hideModal();
      updateWelcomeChrome();
      updateEntryControls();
      document.dispatchEvent(new CustomEvent('v2:volumes'));
      if (window.location.hash === '#/files' || !window.location.hash) {
        if (window.v2filesView && window.v2filesView.load) { window.v2filesView.load(); }
      } else {
        window.location.hash = '#/files';
      }
      toast('ok', '请在文件页上传任意文件以完成首次引导');
    });
    bar.appendChild(goBtn);
    var skip = mkBtn('v2-onb-verify-skip', T('跳过验证'), false);
    skip.addEventListener('click', function () {
      persistPrefs({ seen: true, skipped: { verify: true } });
      currentStep = allRequiredDone(computeSteps(state, prefs)) ? 'done' : nextPendingStep(computeSteps(state, prefs), state);
      render();
      focusStepHeading();
    });
    bar.appendChild(skip);
    body.appendChild(bar);
  }

  function renderCache(body) {
    body.appendChild(heading(T('远程卷本地缓存')));
    if (!state.authenticated) {
      body.appendChild(paragraph(T('请先完成登录与身份。')));
      return;
    }
    body.appendChild(paragraph(T('仅对远程卷（WebDAV / 百度网盘 / S3 等）有意义；本地 default 卷不需要缓存。可在卷详情→本地缓存中开启或切换缓存池。')));
    body.appendChild(paragraph(TP('当前已有缓存池 {{n}} 个。', { n: state.cachePoolCount })));
    if (!state.canManagePools) {
      body.appendChild(paragraph(T('当前账号无缓存池管理权限，可稍后让管理员配置。')));
    }
    var bar = actionsBar();
    if (state.canManagePools) {
      var go = mkBtn('v2-onb-cache-go', T('去创建缓存池'), true);
      go.addEventListener('click', function () {
        persistPrefs({ seen: true, dismissedAt: Date.now() });
        hideModal();
        updateEntryControls();
        window.location.hash = '#/system/cache';
      });
      bar.appendChild(go);
    }
    var skip = mkBtn('v2-onb-cache-skip', T('暂时跳过'), state.canManagePools ? false : true);
    skip.addEventListener('click', function () {
      persistPrefs({ seen: true, skipped: { cache: true } });
      currentStep = allRequiredDone(computeSteps(state, prefs)) ? 'done' : nextPendingStep(computeSteps(state, prefs), state);
      render();
      focusStepHeading();
    });
    bar.appendChild(skip);
    var cont = mkBtn('v2-onb-cache-continue', T('继续'), false);
    cont.addEventListener('click', function () {
      currentStep = allRequiredDone(computeSteps(state, prefs)) ? 'done' : nextPendingStep(computeSteps(state, prefs), state);
      render();
      focusStepHeading();
    });
    bar.appendChild(cont);
    body.appendChild(bar);
  }

  function renderDone(body) {
    body.appendChild(heading(T('首次配置已完成')));
    body.appendChild(paragraph(T('身份与存储已就绪，可以开始上传和管理文件。')));
    body.appendChild(paragraph(TP('登录身份：{{ak}} · 可用卷 {{v}} 个 · 缓存池 {{c}} 个', {
      ak: maskAk(identityKey), v: state.volumes.length, c: state.cachePoolCount
    })));
    var bar = actionsBar();
    var finish = mkBtn('v2-onb-done-finish', T('完成并进入 sproxy'), true);
    finish.addEventListener('click', function () {
      persistPrefs({ seen: true, completedAt: Date.now(), pendingVerify: false });
      hideModal();
      updateEntryControls();
      goHash('#/files');
    });
    bar.appendChild(finish);
    var manage = mkBtn('v2-onb-done-volumes', T('管理卷'), false);
    manage.addEventListener('click', function () { finishAndGo('#/system/volumes'); });
    bar.appendChild(manage);
    var cache = mkBtn('v2-onb-done-cache', T('缓存池'), false);
    cache.addEventListener('click', function () { finishAndGo('#/system/cache'); });
    bar.appendChild(cache);
    var access = mkBtn('v2-onb-done-access', T('凭据管理'), false);
    access.addEventListener('click', function () { finishAndGo('#/system/access'); });
    bar.appendChild(access);
    body.appendChild(bar);
  }

  function finishAndGo(hash) {
    persistPrefs({ seen: true, completedAt: Date.now(), pendingVerify: false });
    hideModal();
    updateEntryControls();
    goHash(hash);
  }

  function goHash(hash) {
    if (window.location.hash === hash) {
      window.dispatchEvent(new HashChangeEvent('hashchange'));
    } else {
      window.location.hash = hash;
    }
  }

  function goRoute(name) {
    // 系统页分区通过 hash 子路径选择；与 console-nav / shell 同一路径。
    if (name === 'volumes') { hideModal(); finishAndMarkSeen(); goHash('#/system/volumes'); return; }
    hideModal();
    finishAndMarkSeen();
    goHash('#/system/' + name);
  }

  function finishAndMarkSeen() {
    persistPrefs({ seen: true, dismissedAt: Date.now() });
    updateEntryControls();
  }

  function open(opts) {
    var o = opts || {};
    var modal = modalEl();
    if (!modal) { return; }
    if (o.step) { currentStep = o.step; }
    if (!state.authenticated) { currentStep = 'identity'; }
    if (o.authTab === 'login' || o.authTab === 'register') { authTab = o.authTab; }
    if (!modalOpen) {
      if (window.v2focusTrap && window.v2focusTrap.markRestore) { window.v2focusTrap.markRestore(modal); }
      var back = backEl();
      if (back) { back.hidden = false; }
      modal.hidden = false;
      modalOpen = true;
    }
    onbBanner('');
    render();
    focusStepHeading();
  }

  function hideModal() {
    var modal = modalEl();
    var back = backEl();
    if (back) { back.hidden = true; }
    if (modal) { modal.hidden = true; }
    modalOpen = false;
    clearPendingRegistration();
    pendingTotpAk = '';
  }

  function dismiss() {
    persistPrefs({ seen: true, dismissedAt: Date.now() });
    hideModal();
    updateEntryControls();
    onbBanner('');
  }

  function onAuthExpiredOrRefresh() {
    if (!api) { return; }
    refreshState({ silent: modalOpen, noAuto: modalOpen }).then(function () {
      if (modalOpen) { render(); }
    });
  }

  function maybeCompleteFromFiles(detail) {
    // 仅真实凭据会话参与「首次配置完成」判定：匿名 loopback 开发/E2E 模式没有身份，
    // 不能向上传流程追加引导完成 toast（会破坏上传 toast 的 i18n/文案契约）。
    if (!state.authenticated || !identityKey) { return; }
    var total = (detail && typeof detail.total === 'number') ? detail.total : 0;
    var files = (detail && typeof detail.files === 'number') ? detail.files : 0;
    var nonEmpty = total > 0 || files > 0;
    if (nonEmpty) {
      state.hasAnyFile = true;
      var shouldComplete = !prefs.completedAt && (prefs.pendingVerify || freshBeforeFile);
      freshBeforeFile = false;
      if (shouldComplete) {
        persistPrefs({ seen: true, completedAt: Date.now(), pendingVerify: false });
        toast('ok', '已完成首次配置，可以开始使用 sproxy');
      }
      updateEntryControls();
      updateWelcomeChrome();
      if (modalOpen && (currentStep === 'verify' || currentStep === 'storage' || currentStep === 'identity' || currentStep === 'cache')) {
        render();
      }
    }
  }

  function bindEsc() {
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Escape' || !modalOpen) { return; }
      if (e.defaultPrevented) { return; }
      // 内层确认框/卷创建弹窗打开时让出 Esc（避免一次按键关两层）。
      if (window.v2confirm && window.v2confirm.isOpen && window.v2confirm.isOpen()) { return; }
      var other = document.querySelector('.modal-backdrop:not([hidden])');
      if (other) { return; }
      e.preventDefault();
      dismiss();
    });
  }

  function init() {
    if (inited) { return; }
    inited = true;
    var wl = el('v2-onboarding-welcome-login');
    if (wl) { wl.addEventListener('click', function () { open({ step: 'identity', authTab: 'login' }); }); }
    var wr = el('v2-onboarding-welcome-register');
    if (wr) { wr.addEventListener('click', function () { open({ step: 'identity', authTab: 'register' }); }); }
    var closeBtn = el('v2-onboarding-close');
    if (closeBtn) { closeBtn.addEventListener('click', dismiss); }
    var back = backEl();
    if (back) { back.addEventListener('click', dismiss); }
    var openBtn = el('v2-onboarding-open');
    if (openBtn) {
      openBtn.addEventListener('click', function () {
        open({ step: defaultStep(state, prefs) });
      });
    }
    var hintOpen = el('v2-onboarding-verify-open');
    if (hintOpen) {
      hintOpen.addEventListener('click', function () { open({ step: 'verify' }); });
    }
    var reopen = el('v2-onboarding-reopen');
    if (reopen) {
      reopen.addEventListener('click', function () {
        if (window.v2settings && window.v2settings.close) { window.v2settings.close(true); }
        open({ step: defaultStep(state, prefs) });
      });
    }
    bindEsc();
    var d = domRef();
    if (d && d.onRouteAway) {
      d.onRouteAway(function () {
        if (!modalOpen) { return; }
        // 路由切换：若正在离开当前页且不是由本模块 goHash 关闭，则收起弹层并记为已见。
        persistPrefs({ seen: true, dismissedAt: Date.now() });
        hideModal();
        updateEntryControls();
      });
    }
    document.addEventListener('v2:identity', function () {
      // 在引导内注册/登录时保留当前展示（如一次性 Secret），静默刷新状态；其余场景正常刷新并自动弹。
      if (modalOpen && currentStep === 'identity') {
        refreshState({ silent: true, noAuto: true });
        return;
      }
      refreshState({ silent: modalOpen, noAuto: modalOpen });
    });
    document.addEventListener('v2:volumes', function () {
      refreshState({ silent: true, noAuto: true }).then(function () {
        // 身份步骤可能正在展示一次性注册凭据：卷刷新不得重渲染覆盖结果区。
        if (modalOpen && currentStep !== 'identity') { render(); }
      });
    });
    document.addEventListener('v2:files-loaded', function (e) {
      maybeCompleteFromFiles(e && e.detail);
    });
    window.addEventListener('v2:lang', function () {
      if (modalOpen) { render(); }
    });
    if (api) {
      refreshState({ initial: true }).then(function () {
        // 若初始未登录且用户已打开欢迎卡操作，不再重复；
      });
    }
  }

  window.v2onboarding = {
    open: open,
    close: dismiss,
    refresh: function () { return refreshState({ noAuto: true, silent: true }); },
    state: function () { return state; },
    prefs: function () { return prefs; }
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = CORE;
  }
})();
