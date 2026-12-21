// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 文件写操作（P1b）：上传 / 新建目录 / 重命名 / 删除 / 批量删除。
// 请求签名复用 sclient/{sig,util,crypto}.js；服务端仍是最终校验方。
'use strict';

(function () {
  if (typeof document === 'undefined') {
    // node 单测入口：导出不依赖 DOM 的纯函数（function 声明提升，故此处可用）。
    // 浏览器分支（document 存在）不受影响，不产生全局污染。
    if (typeof module !== 'undefined' && module.exports) {
      module.exports = {
        isSoftUnsupportedMessage: isSoftUnsupportedMessage,
        fmtSpeed: fmtSpeed
      };
    }
    return;
  }
  var auth = window.v2auth, f = window.v2files, ops = window.v2ops;
  /** 当前「页面默认删除方式」：soft（缺省）/ hard，来自 /api/ui/prefs（设置页写入）。 */
  var deleteModeCache = 'soft';
  /** 「跳过删除二次确认」：true 时危险操作直接执行（用户显式开启；缺省 false = 弹确认）。 */
  var skipConfirmCache = false;
  var util = window.sclientUtil, cryptoLib = window.sclientCrypto, sig = window.sclientSig;
  if (!auth || !f || !ops || !util || !cryptoLib || !sig) { return; }

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  var enc = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.enc : function (x) { return encodeURIComponent(String(x == null ? '' : x)); };
  function view() { return window.v2filesView; }

  /**
   * 旧实现的就地删除（2026-11-30）：这里曾是 toast 的**唯一实现**（所有模块都调
   * `window.v2toast`），但它对所有类型一律 4s 消失 —— 失败提示在用户读完前就没了
   * （parity A7「需支持失败常驻」长期未做）。
   *
   * 现由 `v2/toast.js` 统一提供（失败常驻 + 手动关闭 + 同文案合并 + 条数上限）。
   * 本文件不再自建实现，只在未加载时兜底放行（避免写操作按钮变成静默失败）。
   */
  // toast：唯一实现 `v2/toast.js`。未装配时**响亮失败**（console.warn），
  // 避免写操作按钮变成静默失败（与本文件 errText 的「不得伪造结果」同一纪律）。
  var toast = (typeof window !== 'undefined' && window.v2toastShow)
    ? window.v2toastShow
    : function (kind, msg) { if (window.console && window.console.warn) { window.console.warn('[v2toast 未装配]', kind, msg); } };

  // 模板替换：唯一实现 `v2/dom.js`（`tp`）；node 单测走 require。
  var tpText = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.tp
    : (typeof require === 'function' ? require('./dom.js').tp : function (tpl) { return String(tpl == null ? '' : tpl); });

  var api = window.v2api;
  function T(k) { return (window.v2i18n ? window.v2i18n.t(k) : k); }

  /** 模板 + 命名占位符（`{{name}}`）翻译；`v2i18n` 未加载时回落原文。 */
  function TP(tpl, params) {
    if (typeof window !== 'undefined' && window.v2i18n && window.v2i18n.tp) { return window.v2i18n.tp(tpl, params || {}); }
    return String(tpl || '');
  }

  /** 服务端「外部卷（加密/远端）无回收站」拒绝的稳定前缀（docs/api.md 契约）。 */
  function isSoftUnsupportedMessage(msg) { return /外部卷暂不支持回收站删除/.test(String(msg || '')); }

  /**
   * askHardDelete：软删被「该卷无回收站」拒绝后，**显式告知并确认**改走彻底删除。
   *
   * 为什么必须确认（不得静默降级）：软删是用户显式选择的「可恢复删除」，直接改成硬删 = 静默数据
   * 丢失。但只弹「外部卷暂不支持…请改用硬删」也没告诉用户**怎么改**（页面默认 soft 时无入口）。
   * 返回 Promise<boolean>（确认 true）。
   */
  function askHardDelete(count, name) {
    if (typeof window === 'undefined' || typeof window.v2confirm !== 'function') { return Promise.resolve(false); }
    var msg = count > 0
      ? TP('{{count}} 项文件位于不支持回收站的卷（加密/远端卷），无法移入回收站。是否彻底删除？此操作不可恢复。', { count: count })
      : TP('{{name}} 位于不支持回收站的卷（加密/远端卷），无法移入回收站。是否彻底删除？此操作不可恢复。', { name: name || '' });
    // **回调形态**（confirm-async 门禁）：对话框保持打开语义；Promise 仅用于拿到「取消」信号，
    // 真正的重试在框关闭后执行（失败会 toast 且列表保留，可再点一次）。
    var p = window.v2confirm.open({
      title: T('dlg.hardOnly.title'), message: msg, okText: T('dlg.hardOnly.ok'), danger: true
    }, function () {});
    return p.then(function (v) { return v === true; });
  }

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err），此处只做别名。
  // `typeof window` 守卫是必须的：node 侧 require 本文件时没有 window。
  //
  // **fallback 必须"响亮失败"，不得伪造结果**（2026-12-03 审计）：此前三个视图各写了一份
  // `retryable: true` 的兜底 —— 一旦加载顺序错了，就会把「配额不足/接口不存在」也说成可重试，
  // 正好复活刚修掉的缺陷。现在统一抛错：顺序由 `error-impl-single` 门禁保证，坏了要立刻发现。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function () { throw new Error('v2err not loaded: error-text.js must load before view scripts'); };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function () { throw new Error('v2err not loaded: error-text.js must load before view scripts'); };
  var errInfo = (typeof window !== 'undefined' && window.v2err) ? window.v2err.info : function () { throw new Error('v2err not loaded: error-text.js must load before view scripts'); };

  // **不要在这里再赋值 `window.v2toast`**（2026-12-04 门禁 R80 抓到）：toast 的公共全局
  // 由 `v2/toast.js` 唯一定义。此处曾把内部**委派垫片**赋给同名全局 ⇒ 同一能力两份定义、
  // 谁后加载谁生效，且垫片在 toast.js 未加载时只 console.warn（静默失败）而掩盖装配错误。
  // 本文件自己的调用走上面的局部 `toast()`（已委派 v2toastShow），不需要动全局。

  // ---------- 对话框 ----------
  var dlg = null;

  /**
   * guardArchive 给「打包下载」按钮加在途保护（禁用 + 「打包中…」）。
   *
   * 为什么必须（2026-12-10 实测）：归档是服务端**现场打包**，大目录几十秒到几分钟；此前
   * 按钮点下去不变、也不禁用 ⇒ 用户以为没反应就继续点，并发多个 tar.gz 请求（每个都在服务端
   * 重新读一遍全部文件，白占 IO/带宽）。直接复用唯一实现 `v2inflight.guard`（含 opts 透传）。
   */
  function guardArchive(btn, fn) {
    if (typeof window !== 'undefined' && window.v2inflight && window.v2inflight.guard) {
      return window.v2inflight.guard(btn, fn, { label: '打包中…' });
    }
    return fn;
  }
  function buildDialog() {
    if (dlg) { return dlg; }
    var wrap = document.createElement('div');
    wrap.className = 'modal-backdrop';
    wrap.hidden = true;
    // 校验失败必须显示在**框内**并关联到输入框（与 `v2confirm` 同一契约）：
    // 此前只弹一个全局 toast ⇒ 读屏不知道哪个字段错了，而且框已关掉无法就地改正。
    // `role=dialog` 必须有**可访问名**：此前只有 role，读屏只报「对话框」，
    // 用户听不到这是「新建目录」还是「重命名」（WCAG 4.1.2，2026-12-13 实测）。
    wrap.innerHTML = '<div class="modal" role="dialog" aria-modal="true"' +
      ' aria-labelledby="v2-dlg-title" aria-describedby="v2-dlg-msg">' +
      '<h3 id="v2-dlg-title"></h3><p id="v2-dlg-msg"></p>' +
      '<label class="field" id="v2-dlg-field">名称<input id="v2-dlg-input" autocomplete="off"></label>' +
      '<p id="v2-dlg-err" class="muted" role="alert" aria-live="assertive" hidden></p>' +
      '<div class="modal-actions">' +
      '<button type="button" class="btn" data-dlg="cancel">取消</button>' +
      '<button type="button" class="btn btn-primary" data-dlg="ok">确定</button></div></div>';
    document.body.appendChild(wrap);
    dlg = {
      wrap: wrap,
      title: wrap.querySelector('#v2-dlg-title'),
      msg: wrap.querySelector('#v2-dlg-msg'),
      field: wrap.querySelector('#v2-dlg-field'),
      input: wrap.querySelector('#v2-dlg-input'),
      err: wrap.querySelector('#v2-dlg-err'),
      ok: wrap.querySelector('[data-dlg=ok]'),
      cancel: wrap.querySelector('[data-dlg=cancel]'),
      onOk: null
    };
    dlg.cancel.addEventListener('click', function () { closeDialog(); });
    wrap.addEventListener('click', function (e) { if (e.target === wrap) { closeDialog(); } });
    dlg.ok.addEventListener('click', submitDialog);
    dlg.input.addEventListener('keydown', function (e) { if (e.key === 'Enter') { submitDialog(); } });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && !wrap.hidden) { closeDialog(); }
    });
    return dlg;
  }

  function closeDialog() {
    if (!dlg) { return; }
    dlg.wrap.hidden = true;
    dlg.wrap.setAttribute('aria-hidden', 'true');
    // 释放焦点陷阱并恢复打开前的焦点（否则关闭后落回 <body>）。
    if (typeof dlg.release === 'function') { dlg.release(); dlg.release = null; }
  }

  /** showDialogErr 在框内显示校验错误并把它关联到输入框（空串 = 清除）。 */
  function showDialogErr(msg) {
    if (!dlg || !dlg.err) { return; }
    dlg.err.textContent = msg || '';
    dlg.err.hidden = !msg;
    if (msg) {
      dlg.input.setAttribute('aria-invalid', 'true');
      dlg.input.setAttribute('aria-describedby', 'v2-dlg-err');
      dlg.input.focus();
    } else {
      dlg.input.removeAttribute('aria-invalid');
      dlg.input.removeAttribute('aria-describedby');
    }
  }

  function submitDialog() {
    if (!dlg || !dlg.onOk) { return; }
    var cfg = dlg.cfg;
    var value = cfg.input ? dlg.input.value : '';
    if (cfg.input) {
      // 重命名/移动允许相对路径（a/b/new）；建目录仍是单段名称。
      var v = cfg.allowPath ? ops.validateRelativePath(value) : ops.validateName(value);
      if (!v.ok) { showDialogErr(v.reason); return; }
      value = v.name;
    }
    showDialogErr('');
    var cb = dlg.onOk;
    var btn = dlg.ok;
    var prevText = btn ? btn.textContent : '';
    // 动作在**框内**完成（2026-12-07，人工使用体验）：此前先 `closeDialog()` 再 `cb(value)` ——
    // 失败（如「目标已存在」）时框已关、用户输入丢了，只能看到角落 toast 再重新打开重打一遍。
    var out;
    try {
      out = cb(value);
    } catch (err) {
      showDialogErr(err && err.message ? err.message : String(err));
      return;
    }
    if (!out || typeof out.then !== 'function') {
      closeDialog();   // 同步动作：照旧立即关闭
      return;
    }
    if (btn) { btn.disabled = true; btn.textContent = '处理中…'; }
    out.then(function (msg) {
      closeDialog();
      if (msg) { toast('ok', msg); }
    }, function (err) {
      if (btn) { btn.disabled = false; btn.textContent = prevText; }
      // 失败原因显示在**框内**（输入保留，用户可直接改名重试）。
      showDialogErr(errText(err, '操作'));
    });
  }

  /**
   * 危险操作确认入口：`skip_confirm` 开启时**直接执行**（用户显式一次性授权），
   * 否则照常弹确认框并展示 `${cfg.message}`（实际破坏范围）。
   * 只对 `danger: true` 生效；普通输入框（新建目录/重命名）**始终**需要交互。
   */
  function confirmDanger(cfg) {
    if (cfg && cfg.danger && skipConfirmCache && typeof cfg.onOk === 'function') {
      cfg.onOk(cfg.value || '');
      return;
    }
    // **无输入框的确认统一走 window.v2confirm**（与云端任务的破坏性动作同一实现）：
    // 此前本文件另有一套纯确认渲染，两份实现各自演化（提示文案/danger 样式/Esc 行为
    // 都要求一致）。带输入框的（新建目录/重命名）仍用本文件的 openDialog——那是另一种能力。
    if (cfg && !cfg.input && typeof window.v2confirm === 'function') {
      window.v2confirm({
        title: cfg.title, message: cfg.message, okText: cfg.okText, danger: !!cfg.danger
      }, function () { return typeof cfg.onOk === 'function' ? cfg.onOk(cfg.value || '') : undefined; });
      return;
    }
    openDialog(cfg);
  }

  function openDialog(cfg) {
    buildDialog();
    dlg.cfg = cfg;
    dlg.title.textContent = cfg.title;
    dlg.msg.textContent = cfg.message || '';
    dlg.field.hidden = !cfg.input;
    dlg.input.value = cfg.value || '';
    dlg.ok.textContent = cfg.okText || '确定';
    // 复位 busy 态：上一次提交把 Ok 置为「处理中…」并禁用，若不在每次打开时复位，
    // 下次对话框的「确定」会是**禁用**的（点了没反应）。
    dlg.ok.disabled = false;
    dlg.ok.className = 'btn ' + (cfg.danger ? 'btn-danger' : 'btn-primary');
    dlg.onOk = cfg.onOk;
    showDialogErr('');   // 清掉上一次会话遗留的错误（否则「名称不能为空」会出现在下一次新建目录）
    dlg.wrap.hidden = false;
    dlg.wrap.setAttribute('aria-hidden', 'false');
    // 焦点陷阱（WCAG 2.4.3）：aria-modal 只是声明，Tab 必须留在模态内。
    if (window.v2focusTrap) { dlg.release = window.v2focusTrap.trap(dlg.wrap); }
    // 破坏性确认默认聚焦「取消」（聚焦「确定」时一个回车就执行了）。
    if (cfg.input) { dlg.input.focus(); dlg.input.select(); } else if (cfg.danger) { dlg.cancel.focus(); } else { dlg.ok.focus(); }
  }

  // ---------- 操作 ----------
  /**
   * run 执行一次写操作并提示结果。
   *
   * `okMsg` 可以是函数：`(body) => 文案`。用于「同一成功状态码、不同实际结果」的写面
   * （如 mkdir 已存在 ⇒ 什么都没建），避免界面替服务端编造结论。
   */
  /**
   * runDialog 是「输入对话框里的动作」专用执行器。
   *
   * 与 `run` 的区别：**不吞错误** —— 抛出后由 `submitDialog` 显示在框内（输入保留）；
   * 成功时刷新列表（并登记焦点归位）并把提示语交回对话框（由它 toast + 关框）。
   */
  function runDialog(promise, okMsg) {
    return promise.then(function (body) {
      var msg = typeof okMsg === 'function' ? okMsg(body) : okMsg;
      if (view()) {
        if (typeof view().refocus === 'function') { view().refocus(); }
        view().load();
      }
      return msg;
    });
  }

  function run(promise, okMsg) {
    return promise.then(function (body) {
      toast('ok', typeof okMsg === 'function' ? okMsg(body) : okMsg);
      if (view()) {
        // 列表会整体重渲染 ⇒ 先把「重渲染后把焦点放回列表」的意图登记上（否则焦点落到 body）。
        if (typeof view().refocus === 'function') { view().refocus(); }
        view().load();
      }
    }).catch(function (err) {
      // 走统一映射（用户语言进正文，服务端原文进 title 而非正文）。
      toast('bad', errText(err, '操作'), errTech(err));
    });
  }

  var chunked = window.v2chunked;

  /**
   * 建一行上传进度。
   *
   * 状态机（此前缺失）：
   *   排队中（queued）→ 上传中（running）→ 完成（移除）/ 暂停（paused，可继续）/ 失败（failed，可重试/关闭）。
   * **失败不再直接删行**：以前失败只弹 toast 并移除行，用户看不出**哪个**文件失败、也无法原地重试。
   */
  function uploadItem(file) {
    var box = el('v2-uploads');
    if (!box) { return null; }
    var row = document.createElement('div');
    row.className = 'up-row';
    var name = document.createElement('div');
    name.className = 'up-name';
    name.textContent = file.name;
    // 长文件名在单行里被省略号截断（保持行高稳定）⇒ 必须能悬停看全名。
    name.title = file.name;
    name.setAttribute('data-i18n-skip', '');
    var bar = document.createElement('div');
    bar.className = 'bar';
    var fill = document.createElement('i');
    fill.style.width = '0%';
    bar.appendChild(fill);
    var info = document.createElement('div');
    info.className = 'up-info';
    info.textContent = '0%';
    var acts = document.createElement('div');
    acts.className = 'up-acts';
    var pause = document.createElement('button');
    pause.type = 'button'; pause.className = 'btn btn-sm btn-ghost'; pause.textContent = '暂停';
    var cancel = document.createElement('button');
    cancel.type = 'button'; cancel.className = 'btn btn-sm btn-ghost'; cancel.textContent = '取消';
    acts.appendChild(pause); acts.appendChild(cancel);
    row.appendChild(name); row.appendChild(bar); row.appendChild(info); row.appendChild(acts);
    row.setAttribute('data-state', 'queued');
    row.setAttribute('data-file', file.name);
    box.hidden = false;
    box.appendChild(row);
    var ctrl = (typeof AbortController !== 'undefined') ? new AbortController() : null;
    var item = {
      row: row, fill: fill, info: info, pause: pause, cancel: cancel,
      cancelled: false, pauseRequested: false, started: Date.now(), state: 'queued',
      ctrl: ctrl, signal: ctrl ? ctrl.signal : undefined
    };
    // 取消按钮对**所有路径**都必须生效：此前只有分块上传在开始时绑了监听，
    // 小文件（uploadSimpleFile）与排队中的行点了完全没反应（死按钮）。
    cancel.addEventListener('click', function () { cancelUploadItem(file, item); });
    item.info.textContent = '排队中…';
    pause.hidden = true;   // 排队中不可暂停，进入上传后再显示
    return item;
  }

  /** 取消/关闭上传行：中止在途请求并移除行；失败态的「关闭」只移除不播报取消。 */
  function cancelUploadItem(file, item) {
    if (!item) { return; }
    if (item.state === 'failed') {
      stopStagePoll(item);
      item.row.remove();
      pruneUploadsBox();
      sumUploads();
      return;
    }
    if (item.cancelled) { return; }
    item.cancelled = true;
    item.state = 'cancelled';
    stopStagePoll(item);
    if (item.ctrl && item.ctrl.abort) {
      try { item.ctrl.abort(); } catch (e) { /* 忽略 */ }
    }
    item.row.remove();
    pruneUploadsBox();
    sumUploads();
    announceUpload(uploadSay('已取消上传 {{name}}', file.name));
  }

  /**
   * announceUpload 播报上传的**状态变化**（开始 / 完成 / 失败），不播报百分比。
   *
   * 为什么（2026-12-10 实测）：`#v2-uploads` 容器带 `aria-live="polite"`，而行内的
   * 进度文案每几百毫秒变一次（`44% · 3.7 MB/s · 剩余 1s`）⇒ 读屏会被百分比刷屏，
   * 完整的一句话都要等进度跑完才听得完。改为容器不 live、只播报状态迁移。
   */
  /** uploadSay 用**整句模板 + 命名占位符**生成播报（不拼接，否则英文模式留中文碎片）。 */
  function uploadSay(tpl, name) {
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    return (I && I.tp) ? I.tp(tpl, { name: name }) : String(tpl).replace('{{name}}', name);
  }

  function announceUpload(msg) {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.announce) { d.announce(msg); }
  }

  function fmtSpeed(bytes, ms) {
    if (!ms) { return '—'; }
    var bps = bytes / (ms / 1000);
    if (bps >= 1024 * 1024) { return (bps / 1024 / 1024).toFixed(1) + ' MB/s'; }
    if (bps >= 1024) { return (bps / 1024).toFixed(0) + ' KB/s'; }
    return bps.toFixed(0) + ' B/s';
  }

  function progressHandler(item, total) {
    return function (loaded) {
      var pct = total ? Math.min(100, Math.round(loaded / total * 100)) : 0;
      item.stage = null;
      item.row.removeAttribute('data-stage');
      item.row.setAttribute('data-phase', 'upload');
      item.fill.style.width = pct + '%';
      var elapsed = Date.now() - item.started;
      var speed = fmtSpeed(loaded, elapsed);
      var remain = loaded > 0 ? Math.max(0, Math.round((total - loaded) / (loaded / (elapsed / 1000)))) : 0;
      item.info.textContent = pct + '% · ' + speed + (remain ? ' · 剩余 ' + remain + 's' : '');
    };
  }

  function stopStagePoll(item) {
    if (!item) { return; }
    var fn = item.stageStop;
    item.stageStop = null;
    if (typeof fn === 'function') { fn(); }
    item.stage = null;
  }

  function stageLabel(stage) {
    if (stage === 'encrypt') { return '服务端加密'; }
    if (stage === 'remote') { return '远端卷上传'; }
    return '';
  }

  function stageProgressText(info) {
    var label = TP(stageLabel(info.stage));
    if (info.pct != null && info.total > 0) {
      var size = (f && typeof f.formatSize === 'function') ? f.formatSize : function (n) { return String(n); };
      return TP('{{stage}} {{pct}}% · {{done}} / {{total}}', {
        stage: label, pct: info.pct, done: size(info.done), total: size(info.total)
      });
    }
    return TP(info.stage === 'encrypt' ? '服务端加密中…' : '远端卷上传中…', {});
  }

  /** 启动轮询服务端写入阶段（/upload/status）；返回 stop。无 stage 时显示已耗时。 */
  function startStagePoll(item, query, idleTpl) {
    if (!item) { return function () {}; }
    stopStagePoll(item);
    var started = Date.now();
    var stopped = false;
    var timer = null;
    var inflight = false;
    function updateIdle() {
      if (stopped || item.stage) { return; }
      var sec = Math.max(0, Math.round((Date.now() - started) / 1000));
      item.info.textContent = TP(idleTpl, { sec: sec });
    }
    function schedule() {
      if (!stopped) { timer = setTimeout(tick, 1000); }
    }
    function tick() {
      if (stopped) { return; }
      updateIdle();
      if (inflight) { schedule(); return; }
      inflight = true;
      item.stagePollSeq = (item.stagePollSeq || 0) + 1;
      var tok = (typeof window !== 'undefined' && window.v2latest && window.v2latest.track)
        ? window.v2latest.track('upload-stage:' + query + ':' + item.stagePollSeq)
        : { stale: function () { return false; } };
      api.json('GET', '/upload/status?' + query, { signal: item.signal })
        .then(function (st) {
          if (stopped || tok.stale()) { return; }
          var info = (window.v2uploadStage && window.v2uploadStage.mapStage) ? window.v2uploadStage.mapStage(st) : null;
          if (!info) { return; }
          item.stage = info.stage;
          item.row.setAttribute('data-stage', info.stage);
          if (info.pct != null) { item.fill.style.width = info.pct + '%'; }
          item.info.textContent = stageProgressText(info);
        })
        .catch(function () { /* 旧服务端 / 无会话 / 网络抖动：静默降级 */ })
        .then(function () {
          inflight = false;
          schedule();
        });
    }
    updateIdle();
    schedule();
    item.stageStop = function () {
      stopped = true;
      if (timer) { clearTimeout(timer); timer = null; }
    };
    return item.stageStop;
  }

  function uploadChunkedFile(file, sub, vol, preItem) {
    // preItem：调用方（多文件串行队列）已建好「排队中」行；单文件/续传路径自建。
    var item = preItem || uploadItem(file);
    if (!item) { return Promise.resolve(); }
    var total = file.size;
    item.pause.addEventListener('click', function () {
      if (item.state === 'paused') { run(); return; }
      if (item.state !== 'running' || item.pauseRequested) { return; }
      item.pauseRequested = true;
      // **不要乐观写「已暂停」**：取消要等当前分块返回后才生效。
      // 按钮先显示「已暂停」会让用户以为已经停了、实际还在跑（2026-12-13 实测：
      // 点暂停后 6 秒仍未真正停）。真实进入 paused 才切「继续」。
      item.pause.textContent = T('toast.pausing');
      // 暂停是**异步生效**的（要等当前分块返回 E_CANCELLED 才真的停）⇒ 点击后必须立刻播报
      // 「正在暂停」，否则读屏用户按了之后面板几秒没变化，以为没按到（2026-12-13 实测：
      // 暂停/继续/取消此前**全都没播报**）。
      announceUpload(uploadSay('正在暂停 {{name}}', file.name));
    });
    var run = function () {
      var resumed = item.state === 'paused';
      item.cancelled = false;
      item.pauseRequested = false;
      item.state = 'running';
      item.row.setAttribute('data-state', 'running');
      item.pause.hidden = false;
      item.pause.textContent = '暂停';
      item.cancel.textContent = '取消';
      item.started = Date.now();
      stopStagePoll(item);
      item.row.setAttribute('data-phase', 'hash');
      item.fill.style.width = '0%';
      item.info.textContent = TP('校验文件中…', {});
      announceUpload(uploadSay(resumed ? '继续上传 {{name}}' : '开始上传 {{name}}', file.name));
      return chunked.uploadChunked(file, {
        api: api, util: util, cryptoLib: cryptoLib, shaCtor: window.sclientSha256, join: f.joinSubdir
      }, {
        subdir: sub,
        volume: vol || '',
        signal: item.signal,
        onProgress: progressHandler(item, total),
        onHashProgress: function (loadedHash, totalHash) {
          if (item.cancelled || item.state === 'cancelled') { return; }
          var pct = totalHash ? Math.min(100, Math.round(loadedHash / totalHash * 100)) : 0;
          item.row.setAttribute('data-phase', 'hash');
          item.fill.style.width = pct + '%';
          item.info.textContent = TP('校验文件 {{pct}}% · {{speed}}', {
            pct: pct, speed: fmtSpeed(loadedHash, Date.now() - item.started)
          });
        },
        onChunkRetry: function (info) {
          if (item.cancelled || item.state === 'cancelled') { return; }
          item.row.setAttribute('data-phase', 'upload');
          item.info.textContent = TP('分块 {{idx}} 重试中（第 {{n}} 次）', {
            idx: info.index + 1, n: info.attempt
          });
        },
        onCompleteStart: function (sessionId) {
          if (item.cancelled || item.state === 'cancelled') { return; }
          item.row.setAttribute('data-phase', 'server');
          item.pause.hidden = true; // 服务端处理阶段暂停无意义
          startStagePoll(item, 'upload_id=' + encodeURIComponent(sessionId), '服务端处理中… 已 {{sec}}s');
        },
        onCompleteStop: function () {
          stopStagePoll(item);
        },
        onCompleteRetry: function (info) {
          if (item.cancelled || item.state === 'cancelled') { return; }
          stopStagePoll(item);
          item.row.setAttribute('data-phase', 'repair');
          item.pause.hidden = false;
          item.pause.textContent = '暂停';
          item.fill.style.width = '0%';
          item.info.textContent = TP('修复校验失败的分片（{{n}} 个）…', { n: info.indices.length });
        },
        isCancelled: function () { return !!(item.cancelled || item.pauseRequested); }
      }).then(function (res) {
        if (item.cancelled || item.state === 'cancelled') { return; }
        stopStagePoll(item);
        item.state = 'done';
        item.row.remove();
        pruneUploadsBox();
        sumUploads();
        announceUpload(uploadSay('已上传 {{name}}', file.name));
        uploadOkToast(file.name, res && res.outcome);
        if (view()) { view().load(); }
      }).catch(function (err) {
        // 已取消：行已移除、请求已 abort，不得再误播报「已暂停」或 markFailed。
        if (item.cancelled || item.state === 'cancelled') { return; }
        stopStagePoll(item);
        if (err && err.code === 'E_CANCELLED') {
          item.state = 'paused';
          item.pauseRequested = false;
          item.row.setAttribute('data-state', 'paused');
          item.pause.textContent = '继续';
          item.info.textContent = '已暂停 · ' + (item.info.textContent.split(' · ')[0] || '');
          sumUploads();
          announceUpload(uploadSay('已暂停 {{name}}', file.name));
          return;
        }
        markFailed(item, file, err, function () { run(); });
      });
    };
    return run();
  }

  /**
   * 上传成功 toast：按服务端 `outcome` 区分「新传 / 覆盖 / 未重传」。
   *
   * 背景（2026-12-04）：三种成功此前只有一句「已上传」，而**覆盖与新建的服务端文案完全相同**
   * ⇒ 用户无法知道「我这次是不是真的覆盖了别人的旧版本」。`outcome` 是机器可判定的枚举，
   * 视图只按它分支（**不解析** message 文案）；空值 = 旧服务端未标注 ⇒ 回落「已上传」。
   */
  function uploadOkToast(name, outcome) {
    if (outcome === 'replaced') { toast('ok', T('toast.replaced') + name); return; }
    if (outcome === 'unchanged') { toast('ok', T('toast.exists') + name); return; }
    toast('ok', T('toast.uploaded') + name);
  }

  /** 供「未完成上传」续传复用：按指定目录上传（分块走既有断点逻辑）。 */
  function resumeUpload(file, dir) {
    return uploadChunkedFile(file, dir || '');
  }
  window.v2uploadResume = resumeUpload;

  function uploadSimpleFile(file, rel, vol, item) {
    var signal = item && item.signal;
    return file.arrayBuffer().then(function (buf) {
      var bytes = new Uint8Array(buf);
      return cryptoLib.sha256Hex(bytes).then(function (sum) {
        if (item && item.cancelled) { throw Object.assign(new Error('上传已取消'), { code: 'E_CANCELLED' }); }
        var mp = util.buildMultipart({}, { name: 'file', filename: rel, contentType: 'application/octet-stream', bytes: bytes });
        var path = '/upload' + (vol ? '?volume=' + encodeURIComponent(vol) : '');
        return api.request('POST', path, { body: mp.body, contentType: mp.contentType, headers: ops.uploadHeaders(rel, sum, file.lastModified), signal: signal })
          .then(api.ensureOk)
          .then(function (resp) { return resp.json().catch(function () { return {}; }); })
          .then(function (body) {
            if (item && item.cancelled) { return; }
            if (body && body.success === false) { throw new Error(body.message || '上传失败'); }
            uploadOkToast(file.name, body && body.outcome);
          });
      });
    });
  }

  /**
   * 拖拽上传接线（旧页有，v2 此前缺失）。
   *
   * dragenter/dragleave 会因**子元素**反复触发 ⇒ 用计数抵消；只接受带 Files 的拖拽
   * （拖选文字/链接不应触发上传）。drop 后按 `uploadFiles` 同一条路径上传。
   */
  function initDropUpload() {
    var du = window.v2dropUpload;
    var zone = el('v2-drop-zone');
    var hint = el('v2-drop-hint');
    if (!du || !zone) { return; }
    var depth = 0;
    var show = function (on) {
      zone.hidden = !on;
      // `aria-hidden` 必须与真实可见性一致：HTML 里写死 `aria-hidden="true"`（投放层平时不可见），
      // 打开时不改成 false，读屏就永远读不到「松开即上传 / 上传到哪」（实测拖拽时仍为 true）。
      zone.setAttribute('aria-hidden', on ? 'false' : 'true');
      if (on && hint) {
        hint.textContent = du.hintText(view() ? view().subdir() : '', view() ? view().volume() : '');
      }
    };
    var stop = function (e) { e.preventDefault(); e.stopPropagation(); };
    /** 当前视图是否允许上传（「全部卷」聚合视图不允许）。 */
    var allowed = function () { return f.canUploadTo(view() ? view().volume() : ''); };
    document.addEventListener('dragenter', function (e) {
      if (!du.acceptsDrag(e.dataTransfer && e.dataTransfer.types)) { return; }
      // 不允许上传时不显示投放层（否则会承诺一个做不到的动作）。
      if (!allowed()) { return; }
      stop(e);
      depth = du.bump(depth, 1);
      if (depth === 1) { show(true); }
    });
    document.addEventListener('dragover', function (e) {
      if (!du.acceptsDrag(e.dataTransfer && e.dataTransfer.types)) { return; }
      stop(e);
    });
    document.addEventListener('dragleave', function (e) {
      if (!du.acceptsDrag(e.dataTransfer && e.dataTransfer.types)) { return; }
      stop(e);
      depth = du.bump(depth, -1);
      if (depth === 0) { show(false); }
    });
    document.addEventListener('drop', function (e) {
      if (!du.acceptsDrag(e.dataTransfer && e.dataTransfer.types)) { return; }
      stop(e);
      if (!allowed()) {
        if (window.v2toast) {
          window.v2toast('warn', '请先选择具体卷再用上传（「全部卷」是多卷聚合视图，无法确定上传目标）');
        }
        return;
      }
      depth = 0;
      show(false);
      var files = (e.dataTransfer && e.dataTransfer.files) || [];
      if (files.length) { uploadFiles(files); }
    });
  }

  /**
   * 把一行标成「失败」并挂上重试。
   *
   * 为什么抽出来：分块路径与小文件路径**都必须**有失败态 —— 早期只有分块路径处理，
   * 小文件失败时行永远停在「排队中」（既无原因也无重试），是本次审查发现的真实缺陷。
   *
   * @param {object} item 行对象
   * @param {File} file 源文件
   * @param {Error} err 失败原因
   * @param {function} retry 重试回调（重新发起该文件的上传）
   */
  /**
   * 上传失败：文案走统一映射（`v2errorText`），重试按钮按 `retryable` 决定。
   *
   * 此前直接把 `err.message` 拼进「失败：」——服务端给的是面向开发者的英文短语
   * （`filename 不能为空` / `sync not configured`），且任何失败都给「重试」按钮：入参错误
   * （文件名非法）重试一百次还是同样的错。与横幅同一纪律（见 docs/feature-review/13）。
   */
  function markFailed(item, file, err, retry) {
    announceUpload(uploadSay('上传失败 {{name}}', file.name));
    item.state = 'failed';
    item.row.setAttribute('data-state', 'failed');
    // 走统一映射（别名 errText / errTech 来自 v2/error-text.js 的 window.v2err）。
    var info = errInfo(err, '上传');
    var canRetry = info.retryable;
    item.info.textContent = info.text;
    if (info.tech) { item.info.title = info.tech; }
    item.pause.hidden = true;
    item.cancel.textContent = '关闭';
    if (canRetry && !item.retry) {
      item.retry = document.createElement('button');
      item.retry.type = 'button';
      item.retry.className = 'btn btn-sm';
      item.retry.textContent = '重试';
      item.retry.addEventListener('click', function () {
        item.retry.remove(); item.retry = null;
        item.fill.style.width = '0%';
        retry();
        sumUploads();
      });
      item.cancel.parentNode.insertBefore(item.retry, item.cancel);
    }
    sumUploads();
    // toast 必须带**原因**：行里的详情用户可能没看到（toast 是主动弹出的那个）。
    // 部署实测：8KiB 配额实例上传 20KiB 只弹「上传失败：too-big.bin」，用户完全不知道是配额问题。
    var reason = '';
    var raw = (err && err.message) ? String(err.message).trim() : '';
    if (raw && raw !== info.text) { reason = ' —— ' + raw.slice(0, 80); }
    toast('bad', T('toast.uploadFailed') + file.name + reason);
  }

  /** 队列为空时隐藏容器（多点复用，避免各处重复判断）。 */
  function pruneUploadsBox() {
    var box = el('v2-uploads');
    // 按 `.up-row` 计数而非 children.length：容器里还有常驻的汇总节点（#v2-uploads-sum），
    // 用 children.length 会导致「没有上传行但容器永不隐藏」（实测）。
    if (box && !box.querySelectorAll('.up-row').length) {
      box.hidden = true;
      var sum = el('v2-uploads-sum');
      if (sum) { sum.textContent = ''; }
    }
  }

  /**
   * 顶部汇总：`已完成 x/y · 失败 z`。此前只有逐行进度，多文件时看不出整体还剩多少。
   * 只在容器有 `#v2-uploads-sum` 时渲染（向后兼容）。
   */
  function sumUploads() {
    var box = el('v2-uploads');
    var sum = el('v2-uploads-sum');
    if (!box || !sum) { return; }
    var rows = Array.prototype.slice.call(box.querySelectorAll('.up-row'));
    if (!rows.length) { sum.textContent = ''; return; }
    var count = function (st) {
      return rows.filter(function (r) { return r.getAttribute('data-state') === st; }).length;
    };
    var queued = count('queued');
    var running = count('running');
    var failed = count('failed');
    var paused = count('paused');
    // 文案必须**只统计真在上传的**：此前把 failed/paused/queued 都算进「上传中」，
    // 与旁边的「失败 N」自相矛盾（审查发现的措辞缺陷）。
    var parts = [];
    if (running) { parts.push('上传中 ' + running); }
    if (queued) { parts.push('排队 ' + queued); }
    if (paused) { parts.push('暂停 ' + paused); }
    if (failed) { parts.push('失败 ' + failed); }
    if (!parts.length) { parts.push('共 ' + rows.length + ' 项'); }
    sum.textContent = parts.join(' · ');
  }

  function uploadFiles(files) {
    // 目标目录以 **location.hash** 为准（解析唯一实现：files-view.subdirFromHash）：
    // 点击目录链接后 hashchange 的 load() 可能还没跑完，此时 view().subdir() 仍是旧值；
    // 而上传意图（用户刚点进的目录）已经在 hash 里。没有 hash 时回落 view().subdir()。
    var sub = (view() && typeof view().subdirFromHash === 'function')
      ? view().subdirFromHash() : (view() ? view().subdir() : '');
    // 兜底：必须有**具体卷**（「全部卷」是多卷聚合视图，上传目标不可预期）。
    // UI 已禁用入口，这里再挡一次——拖拽/脚本/旧快捷键都可能绕过按钮状态。
    var vol = view() && view().volume ? view().volume() : '';
    if (!f.canUploadTo(vol)) {
      toast('warn', '请先选择具体卷再用上传（「全部卷」是多卷聚合视图，无法确定上传目标）');
      return;
    }
    var list = Array.prototype.slice.call(files || []);
    if (!list.length) { return; }
    // 串行上传（避免并发抢带宽）：先全部建行显示「排队中」，轮到谁谁才开始。
    var items = list.map(function (file) {
      return { file: file, item: uploadItem(file) };
    });
    sumUploads();
    /** 跑一个文件（分块 / 小文件两条路径，失败都被收敛到行上的 failed 态）。 */
    var attempt = function (pair) {
      var file = pair.file;
      var item = pair.item;
      // 排队中被取消：轮到它时直接跳过（既不发请求也不建失败行）。
      if (item && (item.cancelled || item.state === 'cancelled')) { return; }
      var isChunked = !!(chunked && file.size > chunked.SIMPLE_LIMIT);
      if (isChunked) {
        return uploadChunkedFile(file, sub, vol, item);
      }
      var rel = f.resolveRel(sub || '', file.name, false);
      if (item) {
        item.state = 'running';
        item.row.setAttribute('data-state', 'running');
        item.row.setAttribute('data-phase', 'upload');
        // 小文件走一次性请求（服务端可能还要转存到远端，几十秒很正常）⇒ 没有字节进度，
        // 但**必须**把「排队中…」改成「上传中…」：此前整段时间行内一直写排队中，用户以为卡死
        // （2026-12-15 baidupcs 卷 64KB 实测 ≈20s、嵌套加密 23B ≈70s）。
        item.info.textContent = TP('上传中… 已 {{sec}}s', { sec: 0 });
        item.pause.hidden = true; // 小文件不可暂停（一次性请求），只留取消
        startStagePoll(item, 'filename=' + encodeURIComponent(rel), '上传中… 已 {{sec}}s');
      }
      return uploadSimpleFile(file, rel, vol, item).then(function () {
        if (item) {
          stopStagePoll(item);
          if (item.cancelled || item.state === 'cancelled') { return; }
          item.state = 'done'; item.row.remove(); pruneUploadsBox(); sumUploads();
          announceUpload(uploadSay('已上传 {{name}}', file.name));
        }
      }, function (err) {
        // 已取消：行已移除，不能再标失败/弹失败 toast。
        if (item && (item.cancelled || item.state === 'cancelled')) { return; }
        if (item) { stopStagePoll(item); }
        // **小文件失败也要有失败态**（否则行卡在「排队中」）。
        if (item) { markFailed(item, file, err, function () { attempt(pair); }); }
      });
    };
    // **有限并发**（默认 3）：此前严格串行 —— N 个文件 = N 段带宽空转（每段都要
    // 请求/校验往返，尤其分块上传的 init/complete）。服务端分块会话本就按会话隔离
    // （每会话独立 upload_id），串行只浪费往返延迟。
    // 上限固定 3 而非可配置：再高会抢带宽（「避免并发抢带宽」正是当初串行的理由），
    // 3 是「填满往返空隙」与「不抢带宽」之间的取舍（单文件仍可占满链路）。
    return window.v2uploadPool.runPool(items, attempt, UPLOAD_CONCURRENCY).then(function () {
      if (view()) { view().load(); }
    });
  }

  /** 上传并发上限（固定值，见 uploadFiles 里的权衡说明）。 */
  var UPLOAD_CONCURRENCY = 3;

  function mkdir() {
    // 建目录与上传同一纪律：必须有**具体卷**。不带 `?volume=` 时服务端按 prefer-default
    // 选首个视图卷（`TestMkdir_NoVolumeLandsOnFirstViewVolume` 锁定），在聚合视图里
    // 「建到哪张卷」对用户不可预期 ⇒ 入口已禁用（syncUploadGate），这里再兜底一次。
    var vol = view() && view().volume ? view().volume() : '';
    if (!f.canUploadTo(vol)) {
      toast('warn', '请先选择具体卷再新建目录（「全部卷」是多卷聚合视图，无法确定创建位置）');
      return;
    }
    openDialog({
      title: T('dlg.mkdir.title'), message: T('dlg.mkdir.msg'),
      input: true, value: '', okText: T('dlg.create'),
      onOk: function (name) {
        var rel = relOf(name);
        // **必须带 volume**：否则目录落到默认卷，用户在选中的卷上「建完看不到」。
        return runDialog(api.json('POST', '/mkdir?dirname=' + enc(rel) + '&volume=' + enc(vol)),
          function (body) {
            // 目录已存在（MkdirAll 幂等）⇒ 说真话：什么都没建。
            if (body && body.outcome === 'unchanged') { return T('toast.dirExists') + name; }
            return T('toast.dirCreated') + name;
          });
      }
    });
  }

  /**
   * deleteSingleWithHardFallback：软删被「该卷无回收站」拒绝时，经用户**显式确认**后改走硬删。
   * 用户取消 ⇒ 原样抛出（保留服务端原因，不伪造成功）。
   */
  function deleteSingleWithHardFallback(rel, headers, soft, volume) {
    var volQ = '&volume=' + enc(volume);
    var path = '/delete?filename=' + enc(rel) + '&soft=' + (soft ? 'true' : 'false') + volQ;
    return api.json('POST', path, { headers: headers }).catch(function (err) {
      if (!soft || !isSoftUnsupportedMessage(err && err.message)) { throw err; }
      return askHardDelete(0, rel).then(function (yes) {
        if (!yes) { throw err; }
        return api.json('POST', '/delete?filename=' + enc(rel) + '&soft=false' + volQ, { headers: headers });
      });
    });
  }

  /**
   * batchDeleteWithHardFallback：批量软删里**仅**把「卷不支持回收站」的条目在确认后改走硬删
   * （其余成功/失败原样保留）。返回合并后的逐条结果（供计数与部分失败提示）。
   */
  function batchDeleteWithHardFallback(files, soft) {
    var post = function (fs, s) {
      return api.json('POST', '/api/batch/delete', {
        body: new TextEncoder().encode(JSON.stringify({ soft: s, files: fs })),
        contentType: 'application/json'
      });
    };
    return post(files, soft).then(function (res) {
      var results = (res && res.results) || [];
      var hardOnly = results.filter(function (r) { return !r.success && isSoftUnsupportedMessage(r.message); });
      if (!soft || !hardOnly.length) { return results; }
      return askHardDelete(hardOnly.length, '').then(function (yes) {
        if (!yes) { return results; }
        var names = {};
        hardOnly.forEach(function (r) { names[r.filename] = true; });
        var retry = files.filter(function (f) { return names[f.filename]; });
        return post(retry, false).then(function (r2) {
          var merged = {};
          ((r2 && r2.results) || []).forEach(function (r) { merged[r.filename] = r; });
          return results.map(function (r) { return merged[r.filename] || r; });
        });
      });
    });
  }

  function doDelete(name, isDir, checksum, volume) {
    var sub = view() ? view().subdir() : '';
    var rel = relOf(name);
    var vol = String(volume || (view() && view().volume ? view().volume() : '') || '').trim();
    if (!vol) {
      toast('warn', '请先选择具体卷再删除（「全部卷」聚合视图无法确定目标卷）');
      return;
    }

    confirmDanger({
      title: isDir ? T('dlg.delDir.title') : T('dlg.delFile.title'),
      message: (isDir ? T('dlg.delDir.msg')
        : (deleteMode() === 'hard' ? T('dlg.delFile.hardMsg') : T('dlg.delFile.softMsg'))) + rel,
      danger: true, okText: T('dlg.delete'),
      onOk: function () {
        // 页面按用户配置（设置 → 删除默认方式）**显式**传 soft：
        // 服务端 API 默认语义保持不变（CLI/脚本零回归），配置只决定页面默认行为。
        // 目录删除**不带 volume**：本地卷的 rmdir 刻意按「逻辑目录」语义处理——
        // 同一子目录可因换卷在多卷并存，删「目录 X」应删干净所有卷上的副本（否则留孤儿）
        // （见 pkg/files/write_ops.go RemoveDir 注释与 TestRmdir_LocalVolumeDeletesLogicalDir）。
        var req = isDir
          ? api.json('POST', '/rmdir?dirname=' + enc(rel) + '&force=true&volume=' + enc(vol), {})
          : deleteSingleWithHardFallback(rel, ops.checksumHeader(checksum), deleteMode() !== 'hard', vol);
        // **返回**：大目录 rmdir 可能较慢，对话框保持打开（Ok 变「处理中…」）并阻止重复提交。
        return run(req, function (body) {
          // 服务端 outcome=absent（幂等删除）⇒ 不得声称「已删除」。
          if (body && body.outcome === 'absent') { return T('toast.deleteAbsent') + name; }
          return T('toast.deleted') + name;
        });
      }
    });
  }

  function doRename(name, checksum, isDir, volume) {
    var from = relOf(name);
    var vol = String(volume || (view() && view().volume ? view().volume() : '') || '').trim();
    if (!vol) {
      toast('warn', '请先选择具体卷再重命名（「全部卷」聚合视图无法确定目标卷）');
      return;
    }
    openDialog({
      title: T('dlg.rename.title'),
      message: T('dlg.rename.current') + from + String.fromCharCode(10) + T('dlg.rename.hint'),
      input: true, value: name, okText: T('dlg.save'), allowPath: true,
      onOk: function (newName) {
        // 目标路径：与源同目录（搜索态源是完整路径，必须用其目录前缀，而不是当前 subdir）。
        // 输入里带 "/" 视为**移动到该相对路径**（目录自动创建），否则是同目录改名。
        var dir = from.indexOf('/') >= 0 ? from.slice(0, from.lastIndexOf('/')) : '';
        var to = String(newName || '').indexOf('/') >= 0 ? f.joinSubdir('', newName) : f.joinSubdir(dir, newName);
        // 目录没有单一 checksum：不带校验头（服务端按 Lstat 分派到目录重命名）。
        var opts = isDir ? {} : { headers: ops.checksumHeader(checksum) };
        return runDialog(api.json('POST', '/rename?from=' + enc(from) + '&to=' + enc(to) + '&volume=' + enc(vol), opts),
          function (body) {
            // 服务端 outcome=unchanged 表示「源与目标相同，什么都没做」⇒ 不得说「已重命名」。
            if (body && body.outcome === 'unchanged') { return T('toast.renameNoop'); }
            return T('toast.renamed') + ' ' + newName;
          });
      }
    });
  }

  /** 行名 → 相对路径（搜索态 name 已是完整路径，见 v2files.resolveRel）。 */
  function deleteMode() { return deleteModeCache === 'hard' ? 'hard' : 'soft'; }

  /** 读取页面配置（失败 = soft 安全默认）。 */
  function loadDeleteMode() {
    if (!api) { return Promise.resolve(); }
    return api.json('GET', '/api/ui/prefs')
      .then(function (body) {
        var d = body && body.prefs && body.prefs['delete'];
        deleteModeCache = (d && d.default_mode === 'hard') ? 'hard' : 'soft';
        skipConfirmCache = !!(d && d.skip_confirm);
      })
      .catch(function () { deleteModeCache = 'soft'; skipConfirmCache = false; });
  }
  window.v2deleteMode = {
    mode: deleteMode,
    reload: loadDeleteMode,
    /** 是否跳过删除二次确认（设置页开关；缺省 false）。 */
    skipConfirm: function () { return skipConfirmCache; }
  };

  function relOf(name) {
    var sub = view() ? view().subdir() : '';
    var search = !!(view() && view().search && view().search());
    return f.resolveRel(sub, name, search) || name;
  }

  /** actionVolume：行操作必须携带明确卷（行所在卷优先；聚合视图下目录无单卷 ⇒ 空 ⇒ 调用方必须拒绝）。 */
  function actionVolume(info) {
    var v = (info && info.volume) || (view() && view().volume ? view().volume() : '');
    return String(v || '').trim();
  }

  function selectedFiles() {
    var names = view() ? view().selected() : [];
    return names.map(function (name) {
      var info = view() && view().file ? view().file(name) : null;
      var vol = (info && info.volume) || (view() && view().volume ? view().volume() : '');
      return { name: name, rel: relOf(name), volume: String(vol || '').trim(), info: info || {} };
    });
  }

  function batchRenameSelected() {
    var items = selectedFiles().filter(function (it) { return !it.info || !it.info.isDir; });
    if (!items.length) { toast('warn', '请选择文件（目录请用行内「重命名」，批量仅对文件生效）'); return; }
    if (items.some(function (it) { return !it.volume; })) {
      toast('warn', '请先选择具体卷再批量重命名（无法确定文件所在卷）'); return;
    }
    var wrap = document.createElement('div');
    wrap.className = 'modal-backdrop';
    wrap.innerHTML = '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="v2-br-title">' +
      '<h3 id="v2-br-title">批量重命名 ' + items.length + ' 项</h3>' +
      '<p class="muted">在原名基础上添加前缀/后缀（不改目录）</p>' +
      // 组合校验（「前缀和后缀不能同时为空」）必须落在**框内**并关联到字段：
      // 此前只弹一个 toast ⇒ 读屏不知道哪个字段错了、toast 消失后界面再无提示（2026-12-13 实测）。
      '<p id="v2-br-err" class="muted" role="alert" aria-live="assertive" hidden></p>' +
      '<label class="field">前缀<input id="v2-br-prefix" autocomplete="off" aria-describedby="v2-br-err"></label>' +
      '<label class="field">后缀<input id="v2-br-suffix" autocomplete="off" aria-describedby="v2-br-err"></label>' +
      '<div class="modal-actions"><button type="button" class="btn" data-br="cancel">取消</button>' +
      '<button type="button" class="btn btn-primary" data-br="ok">重命名</button></div></div>';
    document.body.appendChild(wrap);
    var close = function () { wrap.remove(); document.removeEventListener('keydown', onEsc); };
    // 动态创建的模态也要能用 Esc 关闭（自建对话框有 Esc，这两处此前没有 ⇒ 键盘用户被困）。
    var onEsc = function (e) { if (e.key === 'Escape') { e.preventDefault(); close(); } };
    document.addEventListener('keydown', onEsc);
    wrap.addEventListener('click', function (e) { if (e.target === wrap) { close(); } });
    wrap.querySelector('[data-br=cancel]').addEventListener('click', close);
    wrap.querySelector('[data-br=ok]').addEventListener('click', function () {
      var pre = wrap.querySelector('#v2-br-prefix').value;
      var suf = wrap.querySelector('#v2-br-suffix').value;
      var err = wrap.querySelector('#v2-br-err');
      var preEl = wrap.querySelector('#v2-br-prefix');
      var sufEl = wrap.querySelector('#v2-br-suffix');
      var showErr = function (msg) {
        if (!err) { return; }
        err.textContent = msg;
        err.hidden = !msg;
        [preEl, sufEl].forEach(function (n) {
          if (!n) { return; }
          if (msg) { n.setAttribute('aria-invalid', 'true'); } else { n.removeAttribute('aria-invalid'); }
        });
        if (msg && preEl) { preEl.focus(); }
      };
      if (!pre && !suf) { showErr('请填写前缀或后缀（两者不能同时为空）'); return; }
      showErr('');
      // 注意：**不要用 `ops` 做局部名** —— 它会遮蔽模块级 `ops`（`window.v2ops`），
      // 下方 `ops.batchFailSummary(...)` 就会变成「数组没有该方法」（2026-12-13 实测踩到）。
      var opList = items.map(function (it) {
        return {
          from: it.rel,
          to: relOf(pre + it.name + suf),
          checksum: (it.info && it.info.checksum) || '',
          volume: it.volume
        };
      });
      close();
      api.json('POST', '/api/batch/rename', {
        body: new TextEncoder().encode(JSON.stringify({ operations: opList })),
        contentType: 'application/json'
      }).then(function (body) {
        var results = (body && body.results) || [];
        // 逐项汇总（纯函数在 files-ops.batchFailSummary）：**部分失败必须说清哪几项、为什么**。
        var sum = ops.batchFailSummary(results, 3);
        if (!sum.failed.length) {
          toast('ok', tpText('已重命名 {{n}} 项', { n: sum.total }));
        } else {
          var head = sum.failed.join('；') + (sum.more ? tpText('；另有 {{n}} 项', { n: sum.more }) : '');
          toast('warn',
            tpText('重命名 {{ok}}/{{total}} 项成功，{{n}} 项失败',
              { ok: sum.ok, total: sum.total, n: sum.ok === sum.total ? 0 : sum.total - sum.ok }),
            head);
        }
        if (view()) { view().load(); }
      }).catch(function (e) { toast('bad', T('toast.batchRenameFailed') + (e.message || e)); });
    });
    var input = wrap.querySelector('#v2-br-prefix');
    if (input) { input.focus(); }
  }

  /** 目录打包下载：GET /api/archive-dir?dirname=… 流式 tar.gz。 */
  function archiveDir(name) {
    var rel = relOf(name);
    var url = '/api/archive-dir?dirname=' + enc(rel);
    toast('info', '正在打包目录…');
    // 同上：大目录打包很慢，必须让调用方能禁用按钮。
    return api.request('GET', url).then(api.ensureOk).then(function (resp) { return resp.blob(); })
      .then(function (blob) {
        var objURL = URL.createObjectURL(blob);
        var a = document.createElement('a');
        a.href = objURL;
        a.download = name + '.tar.gz';
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(function () { URL.revokeObjectURL(objURL); }, 2000);
        toast('ok', '已开始下载 ' + name + '.tar.gz');
      })
      .catch(function (e) { toast('bad', errText(e, '打包'), errTech(e)); });
  }

  function archiveSelected() {
    var items = selectedFiles();
    if (!items.length) { return Promise.resolve(); }
    var files = items.map(function (it) { return it.rel; });
    toast('info', '正在打包 ' + files.length + ' 项…');
    // **返回 Promise**：批量打包可能几十秒（服务端现场打 tar.gz），按钮的在途保护依赖它。
    return api.request('POST', '/api/archive', {
      body: new TextEncoder().encode(JSON.stringify({ files: files })),
      contentType: 'application/json'
    }).then(api.ensureOk).then(function (resp) { return resp.blob(); })
      .then(function (blob) {
        var url = URL.createObjectURL(blob);
        var a = document.createElement('a');
        a.href = url;
        var d = new Date();
        a.download = 'archive-' + d.toISOString().slice(0, 10) + '.tar.gz';
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(function () { URL.revokeObjectURL(url); }, 2000);
        toast('ok', '已开始下载归档（' + files.length + ' 项）');
      })
      .catch(function (e) { toast('bad', errText(e, '打包'), errTech(e)); });
  }

  function init() {
    initDropUpload();
    var input = el('v2-upload-input');
    if (input) {
      input.addEventListener('change', function () {
        uploadFiles(input.files);
        input.value = '';
      });
    }
    var mk = el('v2-mkdir');
    if (mk) { mk.addEventListener('click', mkdir); }
    // 空目录里的两个出路按钮：**委托到既有按钮**（同一份上传/建目录实现，避免第二套）。
    var eu = el('v2-files-empty-upload');
    if (eu) { eu.addEventListener('click', function () { var b = el('v2-upload-open'); if (b) { b.click(); } }); }
    var em = el('v2-files-empty-mkdir');
    if (em) { em.addEventListener('click', function () { var b = el('v2-mkdir'); if (b) { b.click(); } }); }

    // 上传触发器（真实按钮）→ 原生文件选择器。键盘用户此前到不了这一步：`<label for>` 不可聚焦、
    // file input 又是 hidden。禁用态（聚合视图）与 mkdir 同一纪律：给出原因而不是静默。
    var upOpen = el('v2-upload-open');
    var upInput = el('v2-upload-input');
    if (upOpen && upInput) {
      upOpen.addEventListener('click', function () {
        if (upOpen.getAttribute('aria-disabled') === 'true') {
          toast('warn', '请先选择具体卷再上传（「全部卷」是多卷聚合视图，无法确定目标卷）');
          return;
        }
        upInput.click();
      });
    }

    // 「更多」批量操作：窄屏折叠菜单（宽屏 .more-menu 用 display:contents 直接平铺）。
    // 不用 <details>：闭合的 details 内容不渲染，`display: contents` 覆盖不了浏览器内部隐藏。
    var moreWrap = el('v2-more-actions');
    var moreToggle = el('v2-more-toggle');
    if (moreToggle && moreWrap) {
      // ARIA 必须说真话：宽屏 `.more-menu { display: contents }` ⇒ 菜单项本来就直接平铺可见，
      // 此时 `aria-expanded="false"`（HTML 里写死）会让读屏软件宣布「已折叠」而实际三个按钮都在。
      // 窄屏才是真的可折叠。用同一份媒体查询判断，并跟随窗口变化。
      var narrowMQ = window.matchMedia ? window.matchMedia('(max-width: 760px)') : null;
      var syncExpanded = function () {
        var open = narrowMQ && narrowMQ.matches ? moreWrap.classList.contains('open') : true;
        moreToggle.setAttribute('aria-expanded', open ? 'true' : 'false');
      };
      syncExpanded();
      if (narrowMQ) {
        var onMQ = function () { syncExpanded(); };
        if (narrowMQ.addEventListener) { narrowMQ.addEventListener('change', onMQ); }
        else if (narrowMQ.addListener) { narrowMQ.addListener(onMQ); }
      }
      /**
       * menuItems 返回菜单里**当前可聚焦**的项（禁用项跳过 —— 未勾选文件时三个按钮都禁用）。
       *
       * 键盘支持（2026-12-07，人工使用体验）：`role="menu"` 的语义要求 ↑/↓ 在项之间移动、
       * Home/End 跳首尾、Esc 关闭并把焦点还给触发按钮。此前只有「点开 + Tab」，且**禁用项**
       * 会被 Tab 跳过却没有替代路径 —— 键盘用户打开菜单后可能一个可聚焦项都没有（焦点仍在 toggle 上）。
       */
      var menuItems = function () {
        var box = el('v2-more-menu');
        if (!box) { return []; }
        return Array.prototype.slice.call(box.querySelectorAll('button')).filter(function (b) {
          return b && !b.disabled && !b.hidden;
        });
      };
      var focusItem = function (idx) {
        var items = menuItems();
        if (!items.length) { return; }
        var n = ((idx % items.length) + items.length) % items.length;
        items[n].focus();
      };
      moreToggle.addEventListener('click', function (e) {
        e.stopPropagation();
        moreWrap.classList.toggle('open');
        syncExpanded();
      });
      // 键盘：在 toggle 上按 ↓/↑ 直接展开并把焦点送进菜单（菜单按钮的通用期待）。
      moreToggle.addEventListener('keydown', function (e) {
        if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') { return; }
        e.preventDefault();
        moreWrap.classList.add('open');
        syncExpanded();
        focusItem(e.key === 'ArrowDown' ? 0 : -1);
        // 没勾选文件时三项全禁用 ⇒ 菜单里**一个可聚焦项都没有**，焦点只能留在 toggle 上。
        // 只把菜单展开而不解释，键盘/读屏用户会以为「按了没反应」（实测 2026-12-12）。
        if (!menuItems().length) {
          var domA = (typeof window !== 'undefined') ? window.v2dom : null;
          var IA = (typeof window !== 'undefined') ? window.v2i18n : null;
          var msg = '菜单里没有可用项（先勾选文件）';
          if (domA && domA.announce) { domA.announce((IA && IA.tp) ? IA.tp(msg) : msg); }
        }
      });
      // 菜单内的方向键 / Home / End。
      moreWrap.addEventListener('keydown', function (e) {
        // toggle 自己处理 ↓/↑（展开 + 送焦点进菜单）；这里必须跳过，否则同一次按键会被处理两次
        // （实测：↓ 从 toggle 冒泡到这里，cur=0 ⇒ 又往后跳一项，焦点落到第二项）。
        if (e.target === moreToggle) { return; }
        if (!moreWrap.classList.contains('open')) { return; }
        var items = menuItems();
        if (!items.length) { return; }
        var cur = items.indexOf(document.activeElement);
        if (e.key === 'ArrowDown') { e.preventDefault(); focusItem(cur < 0 ? 0 : cur + 1); return; }
        if (e.key === 'ArrowUp') { e.preventDefault(); focusItem(cur < 0 ? -1 : cur - 1); return; }
        if (e.key === 'Home') { e.preventDefault(); focusItem(0); return; }
        if (e.key === 'End') { e.preventDefault(); focusItem(-1); return; }
      });
      // 点菜单项后收起（否则菜单挡住表格）。
      moreWrap.addEventListener('click', function (e) {
        var t = e.target;
        if (t && t.tagName === 'BUTTON' && t.id !== 'v2-more-toggle') {
          moreWrap.classList.remove('open');
          syncExpanded();
        }
      });
      // 点外部 / Esc 收起。
      document.addEventListener('click', function (e) {
        if (!moreWrap.classList.contains('open')) { return; }
        if (moreWrap.contains(e.target)) { return; }
        moreWrap.classList.remove('open');
        syncExpanded();
      });
      document.addEventListener('keydown', function (e) {
        if (e.key !== 'Escape' || !moreWrap.classList.contains('open')) { return; }
        moreWrap.classList.remove('open');
        syncExpanded();
        moreToggle.focus();
      });
    }
    var br = el('v2-batch-rename'); if (br) { br.addEventListener('click', batchRenameSelected); }
    var ba = el('v2-batch-archive');
    if (ba) { ba.addEventListener('click', guardArchive(ba, archiveSelected)); }
    var batch = el('v2-batch-delete');
    if (batch) {
      batch.addEventListener('click', function () {
        var names = view() ? view().selected() : [];
        if (!names.length) { return; }
        var missingVol = names.some(function (n) {
          var info = view() && view().rowInfo(n);
          return !actionVolume(info);
        });
        if (missingVol) {
          toast('warn', '请先选择具体卷再批量删除（跨卷目录没有单一目标卷）');
          return;
        }
        confirmDanger({
          title: T('dlg.delSel.title'),
          message: deleteMode() === 'hard' ? T('dlg.delSel.hardMsg') : T('dlg.delSel.msg'),
          danger: true, okText: T('dlg.delete'),
          onOk: function () {
            var sub = view() ? view().subdir() : '';
            // 文件走**批量族**（一次请求，服务端逐条聚合）：软/硬由服务端按用户配置决定
            // （此前逐个 /delete 串行，N 个文件 = N 次请求；且批量族此前无软删入口）。
            var files = [];
            var dirs = [];
            names.forEach(function (name) {
              var info = view() && view().rowInfo(name);
              var rel = relOf(name);
              var vol = actionVolume(info);
              if (info && info.isDir) { dirs.push({ rel: rel, volume: vol }); return; }
              files.push({ filename: rel, checksum: info ? info.checksum : '', volume: vol });
            });
            // 进度：目录必须**逐个** /rmdir（无批量族），50 个目录 = 50 次串行请求。
            // 此前 `onOk` 不返回 Promise ⇒ 对话框立刻关闭、之后长时间无任何反馈（用户以为没生效）。
            var total = dirs.length + (files.length ? 1 : 0);
            var done = 0;
            var msgEl = document.getElementById('v2-confirm-msg');
            var tick = function () {
              // 只有多步时才打扰（单文件删除没必要显示进度）。
              if (!msgEl || total < 2) { return; }
              msgEl.textContent = '删除中 ' + done + '/' + total;
            };
            var chain = Promise.resolve();
            if (dirs.length) {
              // 目录必须逐个 /rmdir（无批量族）；不需要 checksum 头。**带 volume** 锁定单卷。
              dirs.forEach(function (d) {
                chain = chain.then(function () {
                  tick();
                  return api.json('POST', '/rmdir?dirname=' + enc(d.rel) + '&force=true&volume=' + enc(d.volume), {})
                    .then(function () { done += 1; });
                });
              });
            }
            if (files.length) {
              chain = chain.then(function () {
                tick();
                // 批量族同样按页面配置**显式**传 soft（与单条一致）。
                // 批量族同样按页面配置**显式**传 soft（与单条一致）；「卷不支持回收站」的条目
                // 经用户确认后改走硬删（显式，不静默降级）。
                return batchDeleteWithHardFallback(files, deleteMode() !== 'hard').then(function (results) {
                  var okN = results.filter(function (r) { return r.success; }).length;
                  if (okN !== results.length) {
                    toast('warn', '已删除 ' + okN + '/' + results.length + ' 项（部分失败）');
                  }
                });
              });
            }
            // **必须返回**：`v2confirm` 见到 Promise 会保持对话框打开、Ok 按钮变「处理中…」
            // 并阻止二次提交；之前在请求发出前就把框关了，用户看不到任何进展。
            return run(chain, T('toast.deleted') + names.length);
          }
        });
      });
    }

    var body = el('v2-file-body');
    if (body) {
      body.addEventListener('click', function (e) {
        var b = e.target.closest('[data-action]');
        if (!b) { return; }
        var name = b.getAttribute('data-file');
        var info = view() && view().rowInfo(name);
        if (!info) { return; }
        var act = b.getAttribute('data-action');
        if (act === 'detail' && window.v2inspector) { window.v2inspector.open(name); return; }
        if (act === 'download' && window.v2preview) {
          var goDownload = function () { return window.v2preview.download(name); };
          if (window.v2inflight) { window.v2inflight.guard(b, goDownload)(); } else { goDownload(); }
          return;
        }
        if (act === 'archive') { guardArchive(b, function () { return archiveDir(name); })(); return; }
        if (act === 'delete') { doDelete(name, info.isDir, info.checksum, info.volume); }
        if (act === 'rename') { doRename(name, info.checksum, info.isDir, info.volume); }
      });
    }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
