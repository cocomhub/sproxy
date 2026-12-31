// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 预览（P1e）：图片/视频（URL 票）/文本（签名请求），复用旧版 video-player 的
// videoPlayerUrl / withUrlSig / isBrowserPlayable —— 不复制签名与可播判定逻辑。
'use strict';

(function () {
  if (typeof document === 'undefined') {
    // node 单测入口：导出不依赖 DOM 的纯函数（function 声明提升，故此处可用）。
    if (typeof module !== 'undefined' && module.exports) {
      module.exports = { ext: ext };
    }
    return;
  }

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };

  var api = window.v2api, auth = window.v2auth, f = window.v2files;
  if (!api || !auth || !f) { return; }

  var TEXT_LIMIT = 512 * 1024;
  var state = { name: '', url: '', mode: 'file' };
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  var enc = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.enc : function (x) { return encodeURIComponent(String(x == null ? '' : x)); };
  function view() { return window.v2filesView; }
  function ext(name) { var i = String(name).lastIndexOf('.'); return i < 0 ? '' : String(name).slice(i).toLowerCase(); }

  function syncCredGlobals() {
    var c = auth.loadCreds(window.sessionStorage);
    window.accessKey = c ? c.ak : '';
    window.accessKeySecret = c ? c.sk : '';
    window.accessKeyID = c ? (c.entryID || '') : '';
  }

  // URL 票 TTL 上限（前端策略上限 3h）。服务端下发值更大时也不超出它。
  var URL_SIG_MAX_MS = 3 * 60 * 60 * 1000;
  var urlSigTTLReady = null;

  /**
   * ensureUrlSigTTL 拉取服务端**实际生效**的 URL 票 TTL（`GET /api/config`）。
   *
   * 为什么必须拉（2026-12-11 真机）：前端曾硬编码 3h 签票，服务端认证器却取到
   * 默认 1h（配置未生效）⇒ 验签 `ErrTTLTooLong` ⇒ `<video>`/`<img>` 全量 401。
   * 现在签票用服务端下发值（不超过前端 3h 上限）；拉取失败保留 video-player.js 的
   * 保守兜底（55min，低于服务端默认 1h）。只请求一次（同一页面的预览共用）。
   */
  function ensureUrlSigTTL() {
    if (urlSigTTLReady) { return urlSigTTLReady; }
    var preset = Number(window.URL_SIG_TTL_MS);
    if (window.URL_SIG_TTL_MS && preset > 0) { urlSigTTLReady = Promise.resolve(); return urlSigTTLReady; }
    if (!api || typeof api.json !== 'function') { urlSigTTLReady = Promise.resolve(); return urlSigTTLReady; }
    urlSigTTLReady = api.json('GET', '/api/config').then(function (body) {
      var ms = Number(body && body.download_token_ttl_ms);
      if (ms > 0) { window.URL_SIG_TTL_MS = Math.min(ms, URL_SIG_MAX_MS); }
    }).catch(function () { /* 保留保守兜底，不阻断预览 */ });
    return urlSigTTLReady;
  }

  function signedUrl(rel, volume) {
    var raw = window.videoPlayerUrl({ filename: rel, volume: volume || '' });
    var q = raw.indexOf('?') >= 0 ? raw.slice(raw.indexOf('?') + 1) : '';
    return ensureUrlSigTTL()
      .then(function () { return window.withUrlSig(q); })
      .then(function (signed) { return '/download?' + signed; });
  }

  /** 悬浮关闭按钮：与头部关闭同源，保证视频控件/全屏态下也能关闭。 */
  function showFloatClose(on) {
    var f = el('v2-pv-float-close');
    if (f) { f.hidden = !on; }
  }

  /**
   * setTitle 设置预览标题（文本 + `title`）。
   *
   * 为什么两处都写（2026-12-11）：长文件名（实测 127 字符）在 1400px 下仍会被裁掉 ——
   * 标题是「这是哪个文件」的唯一线索，必须能看全：CSS 允许换行，`title` 供悬停快速确认。
   */
  function setTitle(name) {
    var t = el('v2-pv-title');
    if (!t) { return; }
    t.textContent = name;
    t.title = name;
    t.setAttribute('data-i18n-skip', '');   // 文件名是数据，不参与翻译
  }

  function resetStage() {
    var img = el('v2-pv-img'), video = el('v2-pv-video'), text = el('v2-pv-text'), msg = el('v2-pv-msg');
    img.hidden = true; img.removeAttribute('src'); img.alt = '';
    video.hidden = true; video.pause(); video.removeAttribute('src'); video.load();
    // 切换文件时必须清掉上一个文件的可访问名（否则读屏会把 A 的名字念成 B 的）。
    video.removeAttribute('aria-label');
    text.hidden = true; text.textContent = '';
    msg.hidden = true; msg.textContent = '';
  }

  /** 当前列表顺序里的相邻文件（跳过目录）；到边界不动。 */
  function neighbor(delta) {
    var v = view();
    if (!v || !state.name || state.mode !== 'file') { return ''; }
    var list = v.state ? v.state.files : [];
    return f.neighborFile(list, state.name, delta);
  }

  /** 切到相邻文件（保持预览打开）。 */
  /**
   * announcePos 播报「第 i / n 个：文件名」。
   *
   * 为什么（2026-12-07，人工使用体验 / 无障碍）：预览里按 ←/→ 只替换画面与标题，**焦点仍在按钮上**
   * ⇒ 读屏用户不知道换到了哪个文件、还剩几张（对话框的 aria-labelledby 变了但 AT 不会重新朗读）。
   */
  function announcePos() {
    // 播报出口统一走 `v2dom.announce`（唯一实现）；缺失时退回直写，保证不静默。
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    var live = d && d.announce ? d : el('v2-live');
    if (!live) { return; }
    var list = view() && view().state ? view().state.files : [];
    var files = (list || []).filter(function (x) { return x && !x.isDir; });
    var idx = -1;
    for (var i = 0; i < files.length; i += 1) { if (files[i].name === state.name) { idx = i; break; } }
    if (idx < 0) { return; }
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    var tpl = '第 {{i}} / {{n}} 个：{{name}}';
    var txt = (I && I.tp) ? I.tp(tpl, { i: idx + 1, n: files.length, name: state.name }) : tpl;
    if (d && d.announce) { d.announce(txt); } else { live.textContent = txt; }
  }

  function step(delta) {
    var name = neighbor(delta);
    if (!name) { return; }
    open(name);
    announcePos();
  }

  /** 刷新「上一张/下一张」按钮的可用状态（标题旁展示位置 i/n）。 */
  function syncSteps() {
    var prev = el('v2-pv-prev');
    var next = el('v2-pv-next');
    var pos = el('v2-pv-pos');
    var hasPrev = !!neighbor(-1);
    var hasNext = !!neighbor(1);
    if (prev) { prev.disabled = !hasPrev; }
    if (next) { next.disabled = !hasNext; }
    if (pos) {
      var list = view() && view().state ? view().state.files : [];
      var files = list.filter(function (x) { return x && !x.isDir; });
      var idx = -1;
      for (var i = 0; i < files.length; i += 1) { if (files[i].name === state.name) { idx = i; break; } }
      pos.textContent = idx >= 0 ? (idx + 1) + ' / ' + files.length : '';
    }
  }

  /** ftrap 返回焦点陷阱能力（唯一实现 v2/focus-trap.js）。 */
  function ftrap() {
    return (typeof window !== 'undefined' && window.v2focusTrap) ? window.v2focusTrap : null;
  }

  /**
   * enterModal 在浮层变可见**之前**调用：记录触发者（关闭后归还焦点）+ 组织焦点进入层内。
   * 顺序很重要：markRestore 必须在 `hidden=false` 之前（否则 activeElement 已是层内元素）。
   */
  function enterModal(overlay) {
    var ft = ftrap();
    if (ft && ft.markRestore) { ft.markRestore(overlay); }
  }

  /** exitModal 在浮层隐藏**之后**调用：清理「归还目标」标记。 */
  function exitModal(overlay) {
    var ft = ftrap();
    if (ft && ft.clearRestore) { ft.clearRestore(overlay); }
  }

  /** focusInto 把焦点移进层内（WCAG 2.4.3：模态打开后焦点不应留在背景）。 */
  function focusInto() {
    var b = el('v2-pv-close');
    if (b) { b.focus(); }
  }

  /**
   * loadTextPreview 用服务端 Range 只读文本预览需要的前段字节。
   *
   * 此前整文件 GET 后在客户端 slice ⇒ 几 GB 的日志/JSON 也会被完整下载到内存。
   * 服务端 GET /download 已支持 Range（含加密卷/S3/外部卷）；旧服务端忽略 Range 时
   * 仍回落整文件并由调用方截断，零回归。
   */
  function loadTextPreview(query, knownSize) {
    var headers = {};
    if (!(typeof knownSize === 'number' && knownSize === 0)) {
      headers.Range = 'bytes=0-' + TEXT_LIMIT; // 多取 1 字节用于判断「是否被截断」
    }
    return api.request('GET', '/download?' + query, { headers: headers }).then(function (resp) {
      if (resp.status === 416) { return ''; } // 空文件 / 不可满足区间 ⇒ 空文本
      return api.ensureOk(resp);
    }).then(function (resp) {
      if (typeof resp === 'string') { return resp; }
      return resp.text();
    });
  }

  // open 返回是否真的打开（false = 文件不在当前列表 / 视图未就绪）。
  // 调用方（深链自动打开）据此决定是否记「已自动打开」——失败不得消费掉深链。
  function open(name) {
    var file = view() ? view().file(name) : null;
    if (!file) { return false; }
    state.name = name;
    var sub = view().subdir();
    var rel = f.resolveRel(sub, name, !!(view().search && view().search()));
    syncCredGlobals();
    resetStage();
    setTitle(name);
    el('v2-pv-meta').textContent = (file.volume || '') + (file.isDir ? ' · 目录' : ' · ' + f.formatSize(file.size));
    var overlay = el('v2-preview');
    enterModal(overlay);
    overlay.hidden = false;
    document.body.classList.add('pv-open');
    showFloatClose(true);
    focusInto();
    state.mode = 'file';
    // 预览打开即同步 `preview=` 到 URL（复制地址栏/预览内「复制链接」即得直达链接）。
    if (view() && typeof view().syncPreviewHash === 'function') { view().syncPreviewHash(name); }
    var copyBtn = el('v2-pv-copy');
    if (copyBtn) { copyBtn.hidden = false; }
    syncSteps();


    var img = el('v2-pv-img'), video = el('v2-pv-video'), text = el('v2-pv-text'), msg = el('v2-pv-msg');
    var type = ext(name);
    var imageType = ['.png', '.jpg', '.jpeg', '.webp', '.gif', '.bmp', '.avif'].indexOf(type) >= 0;
    var textType = ['.txt', '.md', '.json', '.log', '.yaml', '.yml', '.srt', '.csv', '.xml'].indexOf(type) >= 0;

    if (imageType || (window.isBrowserPlayable && window.isBrowserPlayable(name))) {
      signedUrl(rel, file.volume).then(function (url) {
        state.url = url;
        if (imageType) { img.src = url; img.hidden = false; img.alt = name || ''; return; }
        video.src = url; video.hidden = false;
        // 可访问名：读屏聚焦到 <video> 时至少报得出「这是哪个文件」（此前 aria-label 为空）。
        video.setAttribute('aria-label', name || '');
        video.play().catch(function () { /* 自动播放被拒 */ });
      }).catch(function (e) { msg.hidden = false; msg.textContent = '无法生成预览链接：' + (e.message || e); });
      return true;
    }
    if (textType) {
      text.textContent = '加载中…';
      text.hidden = false;
      loadTextPreview('filename=' + enc(rel) + (file.volume ? '&volume=' + enc(file.volume) : ''), file.size)
        .then(function (body) {
          text.textContent = body.length > TEXT_LIMIT ? body.slice(0, TEXT_LIMIT) + String.fromCharCode(10) + '…（已截断）' : body;
        })
        .catch(function (e) { text.textContent = errText(e, '读取'); text.title = errTech(e); });
      return true;
    }
    msg.hidden = false;
    msg.textContent = (window.isBrowserPlayable && !window.isBrowserPlayable(name) && /\.(mp4|mkv|avi|mov|webm|wmv|flv|rmvb)$/i.test(name))
      ? '该视频格式浏览器不支持播放，请下载后用本地播放器打开。'
      : '该类型暂不支持在线预览，请下载查看。';
    return true;
  }

  /**
   * 预览云任务产物（cloud 桶 `<taskID>/<filename>`，需 `kind=cloud_task` 由服务端按 owner 拼接）。
   * 与 open() 共用浮层与判定逻辑；差异只在 URL/读取路径都带 kind=cloud_task。
   */
  function openCloudTask(taskID, filename) {
    if (!taskID || !filename) { return; }
    var rel = String(taskID) + '/' + String(filename);
    var name = String(filename);
    state.cloudRel = rel;
    state.name = name;
    syncCredGlobals();
    resetStage();
    setTitle(name);
    el('v2-pv-meta').textContent = '云端任务 · ' + rel;
    var overlay = el('v2-preview');
    enterModal(overlay);
    overlay.hidden = false;
    document.body.classList.add('pv-open');
    showFloatClose(true);
    focusInto();
    // 云任务产物不在文件列表里 ⇒ 没有可切换的相邻文件。
    state.mode = 'cloud_task';
    var cloudCopyBtn = el('v2-pv-copy');
    if (cloudCopyBtn) { cloudCopyBtn.hidden = true; }
    syncSteps();

    var img = el('v2-pv-img'), video = el('v2-pv-video'), text = el('v2-pv-text'), msg = el('v2-pv-msg');
    var type = ext(name);
    var imageType = ['.png', '.jpg', '.jpeg', '.webp', '.gif', '.bmp', '.avif'].indexOf(type) >= 0;
    var textType = ['.txt', '.md', '.json', '.log', '.yaml', '.yml', '.srt', '.csv', '.xml'].indexOf(type) >= 0;
    var baseQuery = 'filename=' + enc(rel) + '&kind=cloud_task';

    if (imageType || (window.isBrowserPlayable && window.isBrowserPlayable(name))) {
      ensureUrlSigTTL().then(function () { return window.withUrlSig(baseQuery); }).then(function (signed) {
        var url = '/download?' + signed;
        state.url = url;
        if (imageType) { img.src = url; img.hidden = false; img.alt = name || ''; return; }
        video.src = url; video.hidden = false;
        // 可访问名：读屏聚焦到 <video> 时至少报得出「这是哪个文件」（此前 aria-label 为空）。
        video.setAttribute('aria-label', name || '');
        video.play().catch(function () { /* 自动播放被拒 */ });
      }).catch(function (e) { msg.hidden = false; msg.textContent = '无法生成预览链接：' + (e.message || e); });
      return;
    }
    if (textType) {
      text.textContent = '加载中…';
      text.hidden = false;
      loadTextPreview(baseQuery, null)
        .then(function (body) {
          text.textContent = body.length > TEXT_LIMIT ? body.slice(0, TEXT_LIMIT) + String.fromCharCode(10) + '…（已截断）' : body;
        })
        .catch(function (e) { text.textContent = errText(e, '读取'); text.title = errTech(e); });
      return;
    }
    msg.hidden = false;
    msg.textContent = '该类型暂不支持在线预览，请下载查看。';
  }

  function close() {
    var overlay = el('v2-preview');
    if (!overlay || overlay.hidden) { return; }
    overlay.hidden = true;
    document.body.classList.remove('pv-open');
    showFloatClose(false);
    resetStage();
    exitModal(overlay);
    // 关闭文件预览时移除 `preview=`（仍停留在文件页且保留目录/显式卷/搜索词）。
    if (state.mode === 'file' && String(window.location.hash || '').indexOf('#/files') === 0 &&
        view() && typeof view().syncPreviewHash === 'function') {
      view().syncPreviewHash('');
    }
  }

  function toastStart(name) {
    if (window.v2toast) { window.v2toast('ok', '已开始下载 ' + (name || '')); }
  }

  /** copyCurrentLink 复制当前预览的直达 URL（仅在文件预览模式；含显式卷与 preview）。 */
  function copyCurrentLink() {
    if (state.mode !== 'file') { return; }
    var url = (typeof window !== 'undefined' && window.location) ? String(window.location.href || '') : '';
    if (window.v2copy && typeof window.v2copy.text === 'function') {
      window.v2copy.text(url, { okMsg: '链接已复制' });
      return;
    }
    if (window.v2toast) { window.v2toast('warn', '当前环境不支持复制链接'); }
  }

  function download(name) {
    var file = view() ? view().file(name) : null;
    if (!file) { return Promise.resolve(); }
    var rel = f.resolveRel(view().subdir(), name, !!(view().search && view().search()));
    syncCredGlobals();
    return signedUrl(rel, file.volume).then(function (url) {
      var a = document.createElement('a');
      a.href = url; a.download = name;
      document.body.appendChild(a); a.click(); a.remove();
      setTimeout(function () { URL.revokeObjectURL(url); }, 2000);
      toastStart(name);
    }).catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '下载'), errTech(e)); } });
  }

  function init() {
    el('v2-pv-close').addEventListener('click', close);
    var fc = el('v2-pv-float-close');
    if (fc) { fc.addEventListener('click', close); }
    el('v2-pv-backdrop').addEventListener('click', close);
    // 点击舞台空白处关闭（视频/图片区域自身不关闭，避免误触暂停/选中）。
    var stage = el('v2-pv-stage');
    if (stage) {
      stage.addEventListener('click', function (e) { if (e.target === stage) { close(); } });
    }
    // 头部「下载」：按当前预览对象下载（文件走签名 URL，云任务走 kind=cloud_task）。
    var dl = el('v2-pv-download');
    if (dl) {
      var doDownload = function () {
        if (state.mode === 'cloud') { return downloadCloud(state.cloudRel || state.name); }
        return download(state.name);
      };
      var guardedDownload = window.v2inflight ? window.v2inflight.guard(dl, doDownload) : doDownload;
      dl.addEventListener('click', guardedDownload);
    }
    var cp = el('v2-pv-copy');
    if (cp) { cp.addEventListener('click', copyCurrentLink); }
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') { close(); return; }
      // ←/→ 切换同目录的相邻**文件**（跳过目录）——看图/看视频时不必退出重进。
      if (e.target && /^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName)) { return; }
      // **媒体控件接管方向键**：`<video controls>` / `<audio controls>` 的 ←/→ 是「快退/快进」，
      // 被这里抢走会变成「换一个文件」（实测 2026-12-13：聚焦视频按 ←，预览直接跳到上一个文件，
      // 用户想快退却丢了当前视频）。
      if (e.target && /^(VIDEO|AUDIO)$/.test(e.target.tagName)) { return; }
      if (e.key === 'ArrowLeft') { e.preventDefault(); step(-1); }
      else if (e.key === 'ArrowRight') { e.preventDefault(); step(1); }
    });
    var prev = el('v2-pv-prev'); if (prev) { prev.addEventListener('click', function () { step(-1); }); }
    var next = el('v2-pv-next'); if (next) { next.addEventListener('click', function () { step(1); }); }
  }

  /** 云任务产物下载（cloud 桶，kind=cloud_task）。 */
  function downloadCloud(rel) {
    return ensureUrlSigTTL().then(function () { return window.withUrlSig('filename=' + enc(rel) + '&kind=cloud_task'); }).then(function (signed) {
      var a = document.createElement('a');
      a.href = '/download?' + signed;
      a.download = rel.split('/').pop();
      document.body.appendChild(a); a.click(); a.remove();
      toastStart(a.download);
    }).catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '下载'), errTech(e)); } });
  }

  window.v2preview = {
    openCloudTask: openCloudTask, open: open, close: close, download: download };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
