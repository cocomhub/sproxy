// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 文件页（P1a/P1b）：列表渲染 + 选择模型；写操作委托 files-actions.js。
'use strict';

(function () {
  /** partialHintText 生成「结果不完整」提示文案（纯函数，便于单测；卷名去空、去重、保序）。 */
  function partialHintText(vols) {
    var seen = {};
    var names = [];
    (vols || []).forEach(function (v) {
      var n = String(v == null ? '' : v).trim();
      if (!n || seen[n]) { return; }
      seen[n] = true;
      names.push(n);
    });
    if (!names.length) { return '部分卷读取失败，结果可能不完整（可稍后点「刷新」重试）'; }
    return '部分卷读取失败，结果可能不完整：' + names.join('、') + '（可稍后点「刷新」重试）';
  }

  /**
   * KIND_BY_EXT：扩展名 → 类型分组（唯一事实源；只影响名称前「类型方块」的配色）。
   *
   * 为什么按扩展名：服务端列表不返回 MIME，扩展名是客户端唯一可用信号。只做**分组**，
   * 不做真实性判断（`.png` 里装什么无所谓，用户看的是「这行大概是张图」）。
   */
  var KIND_BY_EXT = {
    png: 'img', jpg: 'img', jpeg: 'img', gif: 'img', webp: 'img', svg: 'img', bmp: 'img', ico: 'img', avif: 'img', heic: 'img',
    mp4: 'vid', mkv: 'vid', mov: 'vid', avi: 'vid', webm: 'vid', m4v: 'vid', flv: 'vid', wmv: 'vid', mpg: 'vid',
    mp3: 'aud', wav: 'aud', flac: 'aud', aac: 'aud', ogg: 'aud', m4a: 'aud', opus: 'aud',
    pdf: 'doc', doc: 'doc', docx: 'doc', txt: 'doc', md: 'doc', rst: 'doc', rtf: 'doc', odt: 'doc', tex: 'doc',
    csv: 'sheet', tsv: 'sheet', xls: 'sheet', xlsx: 'sheet', ods: 'sheet',
    zip: 'arch', tar: 'arch', gz: 'arch', tgz: 'arch', bz2: 'arch', xz: 'arch', '7z': 'arch', rar: 'arch', zst: 'arch',
    js: 'code', ts: 'code', jsx: 'code', tsx: 'code', go: 'code', py: 'code', rs: 'code', java: 'code',
    c: 'code', cpp: 'code', h: 'code', hpp: 'code', cs: 'code', rb: 'code', php: 'code', sh: 'code', ps1: 'code',
    html: 'code', css: 'code', scss: 'code', json: 'code', yaml: 'code', yml: 'code', toml: 'code', xml: 'code', sql: 'code'
  };

  /**
   * fileBadge：名称 → 名称列前「类型方块」的 `{ text, cls }`（纯函数，便于单测）。
   *
   * 为什么需要（2026-12-17 实测，审计 C2）：名称列此前是裸文本，一整列文件只能靠逐个读扩展名
   * 分辨类型，图片/视频/文档在视觉上完全一样。方块显示 2~4 字符的扩展名并按大类着色：
   * 零字体依赖（不引图标字体 / SVG sprite ⇒ 不加 CSP 负担与体积），扩展名本身也是用户认识的信息。
   *
   * 边界：`.bashrc` 这类点开头的隐藏文件 **不是**扩展名（点在第 0 位 ⇒ 视为无扩展名）；
   * 超过 5 字符的「扩展名」多半是文件名的一部分（`archive.20261217`）⇒ 同样按无扩展名处理。
   */
  function fileBadge(name, isDir) {
    if (isDir) { return { text: 'DIR', cls: 'ftile ftile-dir' }; }
    var s = String(name == null ? '' : name);
    var dot = s.lastIndexOf('.');
    var ext = (dot > 0 && dot < s.length - 1) ? s.slice(dot + 1).toLowerCase() : '';
    if (!ext || ext.length > 5) { return { text: 'FILE', cls: 'ftile ftile-file' }; }
    return { text: ext.slice(0, 4).toUpperCase(), cls: 'ftile ftile-' + (KIND_BY_EXT[ext] || 'file') };
  }

  // 纯函数导出（node --test）：放在 document 守卫之前，无 DOM 环境也能测。
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {
      partialHintText: partialHintText,
      truncatedHintText: truncatedHintText,
      fileBadge: fileBadge
    };
  }

  if (typeof document === 'undefined') { return; }

  var auth = window.v2auth;
  var f = window.v2files;
  if (!auth || !f) { return; }

  var VOL_KEY = 'sproxy_v2_volume';
  var SUBDIR_KEY = 'sproxy_v2_subdir_by_vol';
  // 排序是**视图偏好**（上次点过哪个列头），本地记忆即可；不进服务端页面配置。
  var SORT_KEY = 'sproxy_v2_sort';
  var PAGE = 200;
  var state = {
    subdir: '', volume: '', query: '', files: [], selected: Object.create(null),
    sort: 'name', order: 'asc', limit: PAGE, offset: 0, total: -1, hasMore: false, loading: false,
    // 排序/搜索/刷新会**整体替换**列表 ⇒ 渲染后应滚回顶部（翻到第 5 页再点排序，停在原处会以为没生效）。
    // 「加载更多」是追加，不置位。
    resetScroll: false,
    // 行内动作（删除/重命名）完成后列表会重渲染 ⇒ 原按钮被销毁、焦点落回 body。
    // 置位后渲染完把焦点放回列表容器（键盘用户不必从头 Tab）。
    refocus: false,
    // keepFocus：刷新/重载前的焦点（`{key, focus}`，见 v2/dom.captureRowFocus）。
    // 刷新会把整表重建 ⇒ 不记录就会把焦点丢到 <body>（键盘用户要重新 Tab 十几下）。
    keepFocus: null,
    // focusAfterAppend：「加载更多」触发时的焦点恢复目标（新数据起始索引）。
    focusAfterAppend: null,
    // viewKey：卷|子目录|搜索|排序 的指纹；变化 ⇒ 清空选择（导航），不变 ⇒ 保留（纯刷新）。
    viewKey: null,
    // booted：是否已完成首屏加载（用于区分「首次恢复」与「用户显式导航」）。
    booted: false,
    // crumbKey / crumbsOpen：深层路径面包屑的「当前路径」与「是否已展开中间段」。
    crumbKey: null, crumbsOpen: false,
    // explicitVolume：当前卷是否必须写进 URL（深链 `?volume=` / 用户手动选卷）；
    // 无显式卷的旧链接保持既有行为（localStorage/单卷自动选择，hash 不带 volume）。
    explicitVolume: false,
    // knownVolumes：`/api/volumes` 返回的卷名（用于校验 URL 指定卷是否真实存在）。
    knownVolumes: [],
    // previewOpenedKey：已经按 URL `?preview=` 打开过的视图键，防止刷新/轮询重复弹预览。
    previewOpenedKey: ''
  };

  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };

  /** 广播侧栏徽标（nav-badges.js 监听；未加载时静默）。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  function badge(route, count) {
    try {
      document.dispatchEvent(new CustomEvent('v2:badge', { detail: { route: route, count: count } }));
    } catch (e) { /* 忽略 */ }
  }

  function subdirFromHash() {
    // 先剥掉 `?…`：`#/files/<dir>?q=x&volume=v&preview=f` 的目录段不能被查询串污染。
    var raw = String(window.location.hash || '').replace(/^#\/?/, '').split('?')[0];
    var parts = raw.split('/');
    if (parts[0] !== 'files') { return ''; }
    try { return decodeURIComponent(parts.slice(1).join('/')); } catch (e) { return ''; }
  }

  /** hash 查询参数统一解析（`#/files[/<dir>]?volume=&q=&preview=`）；缺失/非法返回空串。 */
  function hashParam(name) {
    var h = String(window.location.hash || '');
    var i = h.indexOf('?');
    if (i < 0) { return ''; }
    var qs = h.slice(i + 1);
    var m = new RegExp('(?:^|&)' + name + '=([^&]*)').exec(qs);
    if (!m) { return ''; }
    try { return decodeURIComponent(m[1].replace(/\+/g, ' ')); } catch (e) { return ''; }
  }

  /**
   * queryFromHash 读 `#/files[/<dir>]?q=…` 里的搜索词（2026-12-11 实测缺口）。
   *
   * 为什么需要：文件页是唯一把搜索词**只存在内存**的列表 —— 刷新/复制链接/回退都会丢，
   * 而任务表、事项表早已把 q/status/page 写进 hash。同一族功能两种行为，会让人以为搜索没生效。
   */
  function queryFromHash() {
    return hashParam('q');
  }

  /** volumeFromHash 读深链 `?volume=<卷名>`：显式指定卷优先于 localStorage/单卷选择。 */
  function volumeFromHash() {
    return hashParam('volume').trim();
  }

  /** previewFromHash 读深链 `?preview=<文件名>`：列表加载完成后自动打开该文件预览。 */
  function previewFromHash() {
    return hashParam('preview').trim();
  }

  function hashForSubdir(subdir, q, preview) {
    var h = subdir ? '#/files/' + encodeURIComponent(subdir) : '#/files';
    var params = [];
    // 显式卷才进 URL：旧的无 volume 链接行为不变（测试/旧书签零回归）。
    if (state.explicitVolume && state.volume) { params.push('volume=' + encodeURIComponent(state.volume)); }
    if (q) { params.push('q=' + encodeURIComponent(q)); }
    if (preview) { params.push('preview=' + encodeURIComponent(preview)); }
    return params.length ? h + '?' + params.join('&') : h;
  }

  /** syncSearchHash 把当前搜索词写进 hash（`replaceState`；与任务表/事项表同一口径）。 */
  function syncSearchHash() {
    try { history.replaceState(null, '', hashForSubdir(state.subdir, state.query)); } catch (e) { /* file:// */ }
  }

  /** syncPreviewHash 把当前预览文件写回/移出 hash `preview=`（保留目录/显式卷/搜索词）。 */
  function syncPreviewHash(name) {
    if (String(window.location.hash || '').indexOf('#/files') !== 0) { return; }
    try { history.replaceState(null, '', hashForSubdir(state.subdir, state.query, name || '')); } catch (e) { /* file:// */ }
  }

  /** applyQueryFromHash 深链/刷新/回退时把 hash 里的搜索词同步到状态与输入框。 */
  function applyQueryFromHash() {
    var q = queryFromHash();
    if (q === state.query) { return; }
    state.query = q;
    var s = el('v2-search');
    if (s && s.value !== q) { s.value = q; }
    var c = el('v2-search-clear');
    if (c) { c.hidden = !q; }
  }

  function savedVolumeValue() {
    try { return localStorage.getItem(VOL_KEY) || ''; } catch (e) { return ''; }
  }

  function rememberVolume(v) {
    try {
      if (v) { localStorage.setItem(VOL_KEY, v); } else { localStorage.removeItem(VOL_KEY); }
    } catch (e) { /* 忽略 */ }
  }

  function syncVolumeSelect() {
    var sel = el('v2-volume');
    if (sel && sel.value !== state.volume) { sel.value = state.volume; }
  }

  function toastTemplate(kind, tpl, params) {
    if (typeof window === 'undefined' || !window.v2toast) { return; }
    var I = window.v2i18n;
    window.v2toast(kind, (I && I.tp) ? I.tp(tpl, params) : tpl);
  }

  /**
   * applyHashVolume 把 `?volume=<卷>` 应用到当前状态（最高优先级，不依赖 localStorage）。
   *
   * - 显式 volume：选定该卷并保持 `explicitVolume=true`（后续目录/搜索链接继续携带）；
   * - URL 不再带 volume 时回到 localStorage 偏好（旧链接行为不变）；
   * - 已加载卷列表时，不存在的显式卷回落并移除 URL 参数（不把错卷发到 `/api/files`）。
   */
  function applyHashVolume() {
    var hv = volumeFromHash();
    if (hv) {
      if (state.knownVolumes.length && state.knownVolumes.indexOf(hv) < 0) {
        var fallback = savedVolumeValue();
        if (state.knownVolumes.indexOf(fallback) < 0) { fallback = ''; }
        state.volume = fallback;
        state.explicitVolume = false;
        state.selected = Object.create(null);
        syncVolumeSelect();
        syncUploadGate();
        syncVolumeChrome();
        toastTemplate('warn', '指定的卷不存在：{{name}}', { name: hv });
        try { history.replaceState(null, '', hashForSubdir(subdirFromHash(), queryFromHash(), previewFromHash())); } catch (e) { /* file:// */ }
        return;
      }
      if (!state.explicitVolume || state.volume !== hv) {
        state.volume = hv;
        state.explicitVolume = true;
        state.selected = Object.create(null);
        syncVolumeSelect();
        syncUploadGate();
        syncVolumeChrome();
      }
      return;
    }
    if (state.explicitVolume) {
      state.explicitVolume = false;
      var sv = savedVolumeValue();
      if (state.knownVolumes.length && sv && state.knownVolumes.indexOf(sv) < 0) { sv = ''; }
      if (state.volume !== sv) {
        state.volume = sv;
        state.selected = Object.create(null);
        syncVolumeSelect();
        syncUploadGate();
        syncVolumeChrome();
      }
    }
  }

  /**
   * maybeOpenPreviewFromHash 根据 `?preview=<文件名>` 在列表数据就绪后自动打开预览。
   * 同一视图键只自动打开一次（关掉预览后点刷新/轮询重载不会反复弹）；文件缺失提示一次。
   */
  function maybeOpenPreviewFromHash() {
    var want = previewFromHash();
    if (!want) { state.previewOpenedKey = ''; return; }
    var key = state.volume + '|' + state.subdir + '|' + want;
    if (state.previewOpenedKey === key) { return; }
    var file = null;
    for (var i = 0; i < state.files.length; i += 1) {
      if (state.files[i] && !state.files[i].isDir && state.files[i].name === want) { file = state.files[i]; break; }
    }
    if (!file) {
      if (state.hasMore) { return; }
      state.previewOpenedKey = key;
      toastTemplate('warn', '找不到要预览的文件：{{name}}', { name: want });
      return;
    }
    // **只在真的打开成功后才记「已自动打开」**：`open()` 在文件不在列表 / 预览模块未就绪时
    // 会静默返回；若先记 key 就等于把深链永久消费掉 —— 一次瞬时错配（列表还在换/旧响应）
    // 会让 `?preview=` 再也不打开（CI 上表现为预览深链偶发 30s 超时，2026-12-31）。
    if (window.v2preview && window.v2preview.open(want)) {
      state.previewOpenedKey = key;
    }
  }

  // lastStateKind：最近一次 setState 的 kind。空态（'empty'）的文案与「上传 / 新建目录」出路按钮
  // 依赖 state.volume，而 volume 由 /api/volumes **异步**确定（与 /api/files 并行竞速）⇒ 卷到达后
  // 需要重算一次（见 applyEmptyState / loadVolumes）。非空态与卷无关，重算只会覆盖错误/截断提示。
  var lastStateKind = '';

  /**
   * 列表状态条。
   *
   * `retry` 为真时露出「重试」按钮（外部卷不可达 / 会话过期 / 服务端 5xx 这类
   * **可恢复**失败）—— 这两种失败下用户此前只有「手动刷新整个页面」一条路，
   * 而整页刷新还会再跑一次同样会失败的卷状态前置请求。
   */
  function setState(kind, message, retry, tech, reindex) {
    lastStateKind = kind || '';
    var box = el('v2-files-state');
    if (!box) { return; }
    var text = el('v2-files-state-text');
    var btn = el('v2-files-retry');
    var re = el('v2-files-reindex');
    if (re) { re.hidden = true; }
    // 空目录的出路按钮：只在「真的空」（非搜索 0 匹配、非错误）时显示 —— 搜索无结果时
    // 「上传文件」不是正确答案（用户要的是重建索引/改关键词）。
    var eUp = el('v2-files-empty-upload');
    var eMk = el('v2-files-empty-mkdir');
    // 聚合视图（未选具体卷）不允许上传/建目录 ⇒ 不展示这两个出路按钮（否则点了只弹提示）。
    var isEmptyDir = kind === 'empty' && !tech && !!state.volume;
    if (eUp) { eUp.hidden = !isEmptyDir; }
    if (eMk) { eMk.hidden = !isEmptyDir; }
    if (!kind) {
      box.hidden = true;
      if (text) { text.textContent = ''; }
      if (btn) { btn.hidden = true; }
      return;
    }
    box.hidden = false;
    box.className = 'banner' + (kind === 'error' ? ' banner-warn' : '');
    // 本视图自带 `#v2-files-retry` 重试按钮（e2e 契约），因此不走 v2banner.show 的按钮渲染；
    // 但**播报语义不能少**：错误必须 assertive，否则读屏用户不知道加载失败。
    box.setAttribute('aria-live', (kind === 'warn' || kind === 'error') ? 'assertive' : 'polite');
    box.setAttribute('aria-atomic', 'true');
    if (text) { text.textContent = message; } else { box.textContent = message; }
    if (btn) { btn.hidden = !retry; }
    if (re) { re.hidden = !reindex; }
    if (tech) { box.title = tech; } else { box.removeAttribute('title'); }
  }

  /**
   * applyEmptyState 渲染「列表为空」的状态条（含两个出路按钮的可见性）。
   *
   * 为什么单独抽出来且**可重复调用**：空态文案与「上传 / 新建目录」按钮的可见性都取决于
   * `state.volume`（聚合视图 vs 具体卷），而 `state.volume` 由 `/api/volumes` **异步**确定 ——
   * `init()` 里 `loadVolumes(); load();` 顺序调用，两个请求同时发出并行竞速。若列表先返回，
   * `setState` 计算 `isEmptyDir` 时 `state.volume` 仍为空 ⇒ 按钮被判为 hidden；卷随后到达只刷新
   * 下拉/副标题，不重算列表状态 ⇒ **按钮永久 hidden**（单卷部署 / 慢网络下真实用户看不到出路，
   * `TestV2_EmptyDirOffersActions` 的 63 次 hidden 即此）。故由 `load()` 与 `loadVolumes()` 两处调用。
   */
  function applyEmptyState() {
    if (state.files.length) { return; }
    if (state.query) {
      // 搜索走**内存索引**（列表是实时扫描）：刚上传的文件或非正常退出后，索引可能还没包含它 ——
      // 列表里看得见、搜索说「没有匹配」，用户会以为文件丢了。给一条可执行出路。
      // 整句模板 + 命名占位符（不拼接；中英语序不同，拼接会留中文碎片，i18n 门禁也会红）。
      var tpl = '没有匹配「{{q}}」的文件。若刚上传过，索引可能尚未包含它 —— 可重建索引后重试。';
      var I = (typeof window !== 'undefined') ? window.v2i18n : null;
      var msg = (I && I.tp) ? I.tp(tpl, { q: state.query }) : tpl.replace('{{q}}', state.query);
      setState('empty', msg, false, 'search-index-maybe-stale', true);
    } else if (!state.volume) {
      // 多卷聚合视图：上传/新建目录被禁用（目标卷不确定）⇒ 空态不能再写「可上传…」。
      setState('empty', '当前是「全部卷」聚合视图：请先在右上角选择具体卷，再上传文件或新建目录。');
    } else {
      setState('empty', '此目录为空，可上传文件或新建目录。');
    }
  }

  /**
   * showPartial 提示「本次列表不完整」：某卷列举失败被跳过（服务端 `partial` + `failed_volumes`）。
   *
   * 为什么不静默：失败隔离（一个坏卷不藏起其它卷内容）是对的，但**必须**告诉用户
   * 「这张卷没读到」——否则用户会以为那卷没有这些文件（与「读不到」= 「没有」是同一类缺陷）。
   */
  /** truncatedHintText：搜索结果被预算截断时的提示（与 partial 区分：读得到但没读完）。 */
  function truncatedHintText() {
    return '搜索结果达到上限已截断，可缩小关键词或指定卷后重试';
  }

  function showPartial(vols) {
    setState('error', partialHintText(vols), true, 'partial=true');
  }

  /**
   * renderCrumbs 渲染路径面包屑。
   *
   * **深层路径折叠**（2026-12-10，人工使用体验）：目录层次很深时（实测 20 层），
   * 逐段铺开会占满整行、把表格挤下去，而且中间段几乎不会被点 —— 文件管理器的通行做法是
   * 保留**首段 + 最后两段**，中间折叠成「…」（可点开，`aria-expanded`）。
   * 折叠纯粹是**呈现层**：链接目标不变，展开后与未折叠时逐段一致。
   */
  var CRUMB_COLLAPSE_AT = 5; // 段数（含「全部卷」）超过它才折叠

  function crumbSep(box) {
    var sep = document.createElement('span');
    sep.className = 'muted';
    sep.setAttribute('aria-hidden', 'true');
    sep.textContent = ' / ';
    box.appendChild(sep);
  }

  function crumbLink(box, c, isCurrent) {
    var a = document.createElement('a');
    a.href = hashForSubdir(c.path);
    a.textContent = c.label;
    // 长段名会换行/裁切 ⇒ 悬停可看全名（不改变可见文本）。
    // 根段（「全部卷」）是**界面文案**：title 直接按当前语言生成（applyAttrs 早于本函数运行，
    // 不自己翻译就会在英文模式下留中文）；其后的段名是**路径数据**，必须跳过翻译，
    // 否则名为「版本」的目录在英文模式下会被改成「Versions」（等于改了数据）。
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    // 根段在「选中具体卷」时是**卷名（数据）**，不得翻译；只在「全部卷」聚合态按语言翻译。
    var volRoot = c.path === '' && !!state.volume;
    a.title = (!volRoot && c.path === '' && I && I.tp) ? I.tp(c.label) : c.label;
    if (c.path !== '' || volRoot) { a.setAttribute('data-i18n-skip', ''); }
    if (isCurrent) { a.setAttribute('aria-current', 'page'); }
    box.appendChild(a);
  }

  /** crumbEllipsis 生成折叠按钮：显示「…」，title/aria-label 说明跳过了几层。 */
  function crumbEllipsis(box, hidden) {
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    var label = '展开全部 {{n}} 层路径';
    var txt = (I && I.tp) ? I.tp(label, { n: hidden.length }) : label.replace('{{n}}', hidden.length);
    var b = document.createElement('button');
    b.type = 'button';
    b.className = 'crumb-more';
    b.textContent = '…';
    b.title = txt + '：' + hidden.map(function (x) { return x.label; }).join(' / ');
    b.setAttribute('aria-label', txt);
    b.setAttribute('aria-expanded', 'false');
    b.addEventListener('click', function () {
      state.crumbsOpen = true;
      renderCrumbs(state.subdir);
      var first = document.querySelector('#v2-crumbs a[data-revealed="1"]');
      if (first) { first.focus(); }
    });
    box.appendChild(b);
  }

  function renderCrumbs(subdir) {
    var box = el('v2-crumbs');
    if (!box) { return; }
    box.textContent = '';
    var all = f.crumbsFor(subdir, state.volume || '全部卷');
    // 换目录（含首次渲染）时回到折叠态：展开只在「当前这条路径上」有意义。
    if (state.crumbKey !== subdir) { state.crumbKey = subdir; state.crumbsOpen = false; }
    var collapsed = !state.crumbsOpen && all.length > CRUMB_COLLAPSE_AT;
    if (!collapsed) {
      all.forEach(function (c, i) {
        if (i > 0) { crumbSep(box); }
        var a = document.createElement('a');
        a.href = hashForSubdir(c.path);
        a.textContent = c.label;
        var I2 = (typeof window !== 'undefined') ? window.v2i18n : null;
        a.title = (c.path === '' && I2 && I2.tp) ? I2.tp(c.label) : c.label;
        if (c.path !== '') { a.setAttribute('data-i18n-skip', ''); }
        if (i === all.length - 1) { a.setAttribute('aria-current', 'page'); }
        if (state.crumbsOpen && i > 0 && i < all.length - 2) { a.setAttribute('data-revealed', '1'); }
        box.appendChild(a);
      });
      return;
    }
    var head = all.slice(0, 1);
    var tail = all.slice(all.length - 2);
    var hidden = all.slice(1, all.length - 2);
    head.forEach(function (c) { crumbLink(box, c, false); });
    crumbSep(box);
    crumbEllipsis(box, hidden);
    crumbSep(box);
    tail.forEach(function (c, i) { crumbLink(box, c, i === tail.length - 1); });
  }

  function cell(text, cls, label) {
    var td = document.createElement('td');
    td.textContent = text;
    if (cls) { td.className = cls; }
    // 窄屏卡片化（CSS ≤760px）用 data-label 把列名贴到值前；桌面端不影响视觉。
    if (label) { td.setAttribute('data-label', label); }
    return td;
  }

  function actionBtn(label, name, action) {
    var b = document.createElement('button');
    b.type = 'button';
    // 破坏性动作（删除）用语义色区分：此前 4 个动作逐像素相同地排在行尾，
    // 「删除」紧挨「重命名」，全靠读文字才能确认点对了（2026-12-17 实测）。
    b.className = 'btn btn-ghost btn-sm' + (action === 'delete' ? ' btn-danger' : '');
    b.textContent = label;
    b.setAttribute('data-file', name);
    b.setAttribute('data-action', action);
    return b;
  }

  /**
   * pruneSelection 剔除「已不在当前列表里」的选中项（被删除/改名/不再匹配筛选）。
   *
   * 为什么必须 prune：选择跨刷新保留后就可能出现幽灵键 —— 文件已被别人删掉，
   * 批量删除仍提交它（服务端 `absent` 幂等，但计数与用户认知不符）。
   */
  function pruneSelection() {
    var have = Object.create(null);
    (state.files || []).forEach(function (x) { have[x.name] = true; });
    Object.keys(state.selected || {}).forEach(function (k) {
      if (!have[k]) { delete state.selected[k]; }
    });
  }

  function renderRows(subdir, files) {
    var body = el('v2-file-body');
    if (!body) { return; }
    body.textContent = '';
    // **不在这里清空选择**：`load()` 已按「视图键是否变化」决定清不清（导航变化清空、
    // 纯刷新保留）。此前无条件清空 ⇒ 勾了 10 项后点「刷新」/上传一个文件，选中被静默清空
    // （2026-12-13 实测：勾 2 项 → 刷新 → 选中数 0）。
    files.forEach(function (file) {
      body.appendChild(buildRow(subdir, file));
    });
    if (state.refocus) {
      state.refocus = false;
      var d = (typeof window !== 'undefined') ? window.v2dom : null;
      if (d && d.focusRegion) { d.focusRegion(body.closest('table') || body); }
    } else if (state.keepFocus) {
      // 刷新/重载：把焦点放回**同一行的同一个控件**（行消失则不抢焦点）。
      var dk = (typeof window !== 'undefined') ? window.v2dom : null;
      if (dk && dk.restoreRowFocus) { dk.restoreRowFocus(body, 'data-name', state.keepFocus); }
    }
    state.keepFocus = null;
  }

  /** 追加一页（「加载更多」），不重建已有行（保留滚动位置与勾选）。 */
  function appendRows(subdir, files) {
    var body = el('v2-file-body');
    if (!body) { return; }
    files.forEach(function (file) {
      body.appendChild(buildRow(subdir, file));
    });
  }

  /** 构建单行。 */
  function buildRow(subdir, file) {
    var tr = document.createElement('tr');
    (function () {
      if (file.isDir) { tr.className = 'is-dir'; }

      var pickTd = document.createElement('td');
      var cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.className = 'cb';
      cb.setAttribute('aria-label', '选择 ' + file.name);
      cb.setAttribute('data-name', file.name);
      // 重渲染后 UI 必须与 `state.selected` 一致：只在**同一视图**的刷新里保留选择
      // （见 load() 的 viewKey），这里负责把保留的选中状态画回来。
      if (state.selected && state.selected[file.name]) { cb.checked = true; }
      // 命中区 24×24（label 包裹）：裸 15px 复选框在密集表格里很难点中。
      var hit = document.createElement('label');
      hit.className = 'cb-hit';
      hit.appendChild(cb);
      pickTd.appendChild(hit);
      tr.appendChild(pickTd);

      var nameTd = document.createElement('td');
      // `clip`：超长文件名/路径必须换行（`overflow-wrap:anywhere`），否则整张表被撑宽、
      // 右侧操作列被推到屏幕外（`.clip` 样式早就有、但此前**没有任何视图用它**）。
      nameTd.className = 'clip name';
      // 类型方块：装饰性（扩展名已在文件名里）⇒ `aria-hidden`；目录例外，方块是行内唯一的
      // 「这是目录」标志（服务端目录名不带斜杠），必须能被读屏读到（见 fileBadge 注释）。
      var badge = fileBadge(file.name, file.isDir);
      var tile = document.createElement('span');
      tile.className = badge.cls;
      tile.textContent = badge.text;
      if (file.isDir) { tile.title = '目录'; } else { tile.setAttribute('aria-hidden', 'true'); }
      nameTd.appendChild(tile);
      var link = document.createElement('a');
      link.href = file.isDir ? hashForSubdir(state.query ? file.name : f.joinSubdir(subdir, file.name)) : '#';
      if (!file.isDir) { link.setAttribute('data-preview', file.name); }
      link.textContent = file.name;
      link.className = 'mono';
      // 长名字在窄屏卡片模式会折成很多行 ⇒ 悬停/长按可看完整名字（可见文本不变）。
      link.title = file.name;
      link.setAttribute('data-i18n-skip', '');
      nameTd.appendChild(link);
      tr.appendChild(nameTd);

      var volTd = document.createElement('td');
      if (file.volume) {
        var pill = document.createElement('span');
        pill.className = 'pill ' + (file.volumeCategory === 'wrapper' ? 'pill-warn' : 'pill-info');
        pill.textContent = file.volume;
        volTd.appendChild(pill);
      } else if (file.isDir) {
        // 目录条目在服务端**不绑定单卷**（聚合视图下是可跨卷的逻辑目录；单卷视图下省略该字段）——
        // 显示「—」会让用户以为"卷未知/丢了"（2026-12-07，人工使用体验）。
        // 单卷视图：目录就在当前卷；聚合视图：明确写「跨卷」并解释。
        if (state.volume) {
          var ownPill = document.createElement('span');
          ownPill.className = 'pill pill-info';
          ownPill.textContent = state.volume;
          volTd.appendChild(ownPill);
        } else {
          volTd.textContent = '跨卷';
          volTd.className = 'muted';
          volTd.title = '聚合视图下的逻辑目录：同名目录可能分布在多个卷';
        }
      } else {
        volTd.textContent = '—';
        volTd.className = 'muted';
      }
      volTd.setAttribute('data-label', '卷');
      tr.appendChild(volTd);

      tr.appendChild(cell(file.isDir ? '—' : f.formatSize(file.size), 'r num', '大小'));
      tr.appendChild(cell(f.formatTime(file.modTime), 'num muted', '修改'));
      // 「有 / —」不可读：用户不知道"—"是"校验失败"还是"没有登记"。改成明确词，并给未登记补说明。
      var cks = cell(file.checksum ? '已登记' : '未登记', file.checksum ? '' : 'muted', '校验');
      if (!file.checksum) { cks.title = '服务端未登记该文件的校验和（不影响下载；秒传/去重不生效）'; }
      tr.appendChild(cks);

      var actTd = document.createElement('td');
      actTd.className = 'r actions';
      actTd.appendChild(actionBtn('详情', file.name, 'detail'));
      if (!file.isDir) {
        actTd.appendChild(actionBtn('下载', file.name, 'download'));
      } else {
        actTd.appendChild(actionBtn('打包下载', file.name, 'archive'));
      }
      // 目录也支持重命名/移动（服务端已支持整棵子树搬迁，无需 checksum）。
      actTd.appendChild(actionBtn('重命名', file.name, 'rename'));
      actTd.appendChild(actionBtn('删除', file.name, 'delete'));
      tr.appendChild(actTd);

      tr.setAttribute('data-name', file.name);
      tr.setAttribute('data-dir', file.isDir ? '1' : '');
      tr.setAttribute('data-checksum', file.checksum || '');
      tr.setAttribute('data-volume', file.volume || '');
    })();
    return tr;
  }

  function syncSelection() {
    var n = Object.keys(state.selected).length;
    // 禁用态必须说明原因（与上传入口同一纪律，2026-12-07）：此前只是把批量按钮置灰，
    // 用户勾错地方（或没看到行内复选框）时不知道"为什么不能点"。
    var why = '先勾选文件（可用表头复选框全选已加载项）';
    ['v2-batch-delete', 'v2-batch-rename', 'v2-batch-archive'].forEach(function (id) {
      var b = el(id);
      if (!b) { return; }
      b.disabled = n === 0;
      if (n === 0) { b.title = why; } else { b.removeAttribute('title'); }
    });
    var all = el('v2-select-all');
    if (all) { all.checked = n > 0 && n === state.files.length; }
    // 「全选」只覆盖**已加载**的行（列表是请求分页的）—— 必须把这个范围写出来，
    // 否则用户以为选中了整个目录（批量删除的作用面与认知不符）。
    if (all && f.selectAllHint) {
      var hint = f.selectAllHint({ loaded: state.files.length, total: state.total, hasMore: state.hasMore });
      all.setAttribute('aria-label', hint.title);
      all.title = hint.title;
      var cell = all.parentNode;
      if (cell && cell.firstChild === all) {
        // 用 title 说明（表头宽度只有 34px，放不下文字标签）。
        if (hint.warn) { all.setAttribute('data-scope-warn', '1'); } else { all.removeAttribute('data-scope-warn'); }
      }
    }
    var count = el('v2-count');
    if (count) { count.textContent = countText(n); }
    // 选择工具条：有选中项时出现，并给出「取消选择」入口（v1 有、v2 此前缺）。
    var bar = el('v2-sel-bar');
    if (bar) { bar.hidden = n === 0; }
    var selCount = el('v2-sel-count');
    if (selCount) { selCount.textContent = n > 0 ? ('已选 ' + n + ' 项') : ''; }
    badge('files', state.files.length);
    renderSortMarks();
  }

  /** 计数文案：有 total 时「已加载 X / 共 Y」，否则只有已加载数（不编造总数）。 */
  function countText(selected) {
    var loaded = state.files.length;
    var base = state.total >= 0 ? (loaded + ' / ' + state.total + ' 项') : (loaded + ' 项');
    return base + (selected ? ' · 已选 ' + selected : '');
  }

  function renderSortMarks() {
    ['name', 'size', 'time'].forEach(function (fld) {
      var n = el('v2-sort-' + fld);
      if (n) { n.textContent = f.sortMark({ sort: state.sort, order: state.order }, fld); }
    });
    // 表头的 `aria-label` 必须是**动态**的（2026-12-07，人工使用体验 / 无障碍）：
    // HTML 里写死「按名称排序」⇒ 一旦已按名称降序，读屏仍说「按名称排序」，
    // 用户不知道再按一次会发生什么，也不知道当前是升序还是降序（`aria-sort` 虽在，
    // 但静态 aria-label 覆盖单元格内文，箭头符号也不会被朗读）。
    // 口径与主题切换一致：`aria-label` 描述「按下去会变成什么」，当前状态由 `aria-sort` 承担。
    // **整句模板 + 命名占位符**（不拼接变量）：i18n 词典里是 `按{{col}}升序排序` 等整句，
    // 英文模式下语序不同也能正确翻译（拼接会把中文碎片留在 aria-label 里 —— 实测 i18n 属性门禁抓到）。
    var COL = { name: '名称', size: '大小', time: '修改时间' };
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    Array.prototype.forEach.call(document.querySelectorAll('th.sortable'), function (th) {
      var fld = th.getAttribute('data-sort');
      var active = fld === state.sort;
      var desc = active && state.order === 'desc';
      th.setAttribute('aria-sort', active ? (desc ? 'descending' : 'ascending') : 'none');
      var col = COL[fld] || fld || '';
      var tpl;
      if (!active) { tpl = '按{{col}}升序排序'; }
      else if (desc) { tpl = '{{col}}当前降序，按下改为升序'; }
      else { tpl = '{{col}}当前升序，按下改为降序'; }
      // 列名必须走 **tp（尊重当前语言）**：`text()` 是 zh→en 查表、**不看当前语言** ⇒
      // 中文模式也会把「名称/大小」换成 `Name/Size`，拼出「按Size升序排序」这种中英混杂的
      // aria-label（实测）。钢则同面包屑：语言相关的文案一律 `tp`。
      var colText = (I && I.tp) ? I.tp(col) : ((I && I.text) ? (I.text(col) || col) : col);
      var label = (I && I.tp) ? I.tp(tpl, { col: colText }) : tpl;
      th.setAttribute('aria-label', label);
      th.title = label;
      // i18n 的属性管线会按 `data-{zh,en}-aria-label` 重放属性：把**当前语言**的动态文案同步进去，
      // 否则一次语言往返会把动态 label 覆盖回静态文案（实测：并行跑 i18n 用例时排序 label 变「按大小排序」）。
      var lang = (I && I.lang) ? I.lang() : 'zh';
      th.setAttribute('data-' + (lang === 'en' ? 'en' : 'zh') + '-aria-label', label);
    });
  }

  /** 「加载更多」区：仅当服务端还有更多时显示，并说明已加载/总数。 */
  function renderLoadMore() {
    var wrap = el('v2-load-more-wrap');
    var hint = el('v2-load-more-hint');
    if (!wrap) { return; }
    wrap.hidden = !state.hasMore;
    if (hint) {
      hint.textContent = state.hasMore
        ? ('已加载 ' + state.files.length + (state.total >= 0 ? ' / ' + state.total : '') + ' 项')
        : '';
    }
  }

  function listPath() {
    return f.listURL({
      subdir: state.subdir, volume: state.volume, query: state.query,
      sort: state.sort, order: state.order, limit: state.limit, offset: state.offset
    });
  }

  /** 按卷记忆子目录（切换卷时回到该卷上次目录；无记录则根）。 */
  function subdirMap() {
    try { return JSON.parse(localStorage.getItem(SUBDIR_KEY) || '{}') || {}; } catch (e) { return {}; }
  }

  function rememberSubdir(vol, subdir) {
    var m = subdirMap();
    if (subdir) { m[vol || ''] = subdir; } else { delete m[vol || '']; }
    try { localStorage.setItem(SUBDIR_KEY, JSON.stringify(m)); } catch (e) { /* 忽略 */ }
  }

  function subdirForVolume(vol) {
    return subdirMap()[vol || ''] || '';
  }

  /**
   * 加载列表。
   * @param {boolean} [reset] 默认 true：重置分页到第一页（切换目录/排序/卷/搜索时）；
   *   「加载更多」传 false（沿用已递增的 offset 追加）。
   */
  function load(reset) {
    if (reset !== false) { state.offset = 0; }
    // 记录「当前焦点在文件表的哪一行、哪个行内按钮」：刷新（按钮/轮询/重载）会把整表重建，
    // 此前焦点直接掉到 <body>（实测 2026-12-13：Tab 到第 5 行「详情」，点刷新后焦点消失）。
    var d0 = (typeof window !== 'undefined') ? window.v2dom : null;
    var keepFocus = (d0 && d0.captureRowFocus) ? d0.captureRowFocus(el('v2-file-body'), 'data-name') : null;
    var subdir = subdirFromHash();
    // URL 显式卷优先（深链/回退/手动改 hash）；之后再应用搜索词。
    applyHashVolume();
    // 搜索词优先取 hash（深链/刷新/回退），并把「hash → 输入框」同步一次（见 queryFromHash）。
    applyQueryFromHash();
    // 「按卷记忆子目录」只用于**恢复**：首次打开、切卷。
    // 显式导航（hashchange 到 #/files 或 #/files/xxx）一律以 hash 为准 —— 否则用户点面包屑
    // 「全部卷」会被弹回上次子目录，看起来像"根目录点不进去"。
    if ((!state.booted || window.__v2volSwitch) && state.volume && subdir === '') {
      subdir = subdirForVolume(state.volume);
    }
    window.__v2volSwitch = false;
    state.booted = true;
    if (state.volume && subdir) { rememberSubdir(state.volume, subdir); }
    state.subdir = subdir;
    // 视图键 = 卷 + 子目录 + 搜索词 + 排序：变了说明用户**换了视图**（选中项不再可见，
    // 保留会导致「对看不见的文件操作」）⇒ 清空；只是数据刷新（刷新按钮/上传完成/轮询）
    // ⇒ 保留选择（此前无条件清空，勾了多项后一次刷新就静默丢失）。
    // 注意：**不要把 volume 放进指纹** —— 它由 `loadVolumes()` 异步确定，首次 load 时还是空，
    // 刷新时就变成 'default' ⇒ 指纹「变化」导致选择被误清空（2026-12-13 实测）。
    // 切卷属于导航，由 `#v2-volume` 的 change 处理器显式清空。
    var viewKey = [subdir, state.query || '', state.sort, state.order].join('|');
    if (state.viewKey !== viewKey) {
      state.selected = Object.create(null);
      state.viewKey = viewKey;
    }
    renderCrumbs(subdir);
    setState('', '');
    var append = state.offset > 0;
    var body = el('v2-file-body');
    if (body && !append) { body.textContent = ''; }
    var count = el('v2-count');
    if (count && !append) { count.textContent = '加载中…'; }

    var path = listPath();
    var api = window.v2api;
    state.loading = true;
    // 最新请求胜出：快速切换目录/卷/排序时，**先发出但后返回**的响应必须丢弃，
    // 否则屏幕显示旧目录内容而面包屑写着新目录（无任何提示的错配）。
    // 唯一实现见 v2/latest.js（`latestToken` 统一入口）。
    var tok = latestToken('files');
    (api ? api.json('GET', path) : Promise.reject(new Error('api 未装配')))
      .then(function (payload) {
        if (tok.stale()) { state.loading = false; return; }
        var meta = f.parseListMeta(payload);
        var page = f.normalizeFiles(payload);
        state.keepFocus = keepFocus;   // 交给 renderRows（渲染完成后恢复）
        state.total = meta.total;
        state.hasMore = meta.hasMore;
        state.files = append ? state.files.concat(page) : page;
        state.loading = false;
        if (append) {
          appendRows(subdir, page);
          // 焦点落在**新加载的第一行**（此前掉到 body）。行已不存在时 setRowFocus 自己返回 false。
          if (state.focusAfterAppend != null) {
            var firstNew = state.files[state.focusAfterAppend];
            state.focusAfterAppend = null;
            var dA = (typeof window !== 'undefined') ? window.v2dom : null;
            if (firstNew && dA && dA.setRowFocus) {
              dA.setRowFocus(el('v2-file-body'), 'data-name', firstNew.name);
            }
          }
        } else { renderRows(subdir, state.files); }
        if (!append && state.resetScroll) {
          state.resetScroll = false;
          var tbl = el('v2-file-body') ? el('v2-file-body').closest('table') : null;
          var d = (typeof window !== 'undefined') ? window.v2dom : null;
          if (tbl && d && d.scrollListIntoView) { d.scrollListIntoView(tbl); }
        }
        pruneSelection();
        syncSelection();
        renderLoadMore();
        // 首次引导监听：文件列表成功加载后通知真实可见文件数（用于验证步骤自动完成）。
        try {
          document.dispatchEvent(new CustomEvent('v2:files-loaded', {
            detail: { total: state.total, files: state.files.length, volume: state.volume || '', query: state.query || '' }
          }));
        } catch (e) { /* 旧环境无 CustomEvent 时忽略 */ }
        // 读面契约：聚合视图下某卷列举失败 ⇒ 服务端标 `partial` + 失败卷名。
        // 不提示的话，「读不到」与「本来没有」在界面上完全一样（历史缺陷）。
        if (payload && payload.partial) {
          showPartial(payload.failed_volumes || []);
        } else if (payload && payload.truncated) {
          // 读面：**读得到但没读完**也要说（否则用户以为这就是全部命中）。
          setState('error', truncatedHintText(), true, 'truncated=true');
        }
        // 空态（含两个出路按钮的可见性）统一走 applyEmptyState()：它也由 loadVolumes() 在卷
        // 异步到达后重算一次，避免两处判据漂移（见 applyEmptyState 注释）。
        applyEmptyState();
        // 深链 `?preview=<文件名>`：列表就绪后自动打开预览（同一视图键只自动一次）。
        maybeOpenPreviewFromHash();
      })
      .catch(function (err) {
        if (tok.stale()) { return; }
        state.loading = false;
        if (count) { count.textContent = '—'; }
        badge('files', null);
        if (!append) { state.files = []; }
        renderLoadMore();
        // 可恢复失败（网络/5xx/卷不可达）给重试按钮；鉴权/未启用/入参错不给假出路。
        var info = describeError(err, '加载');
        setState('error', info.text, info.retryable, info.tech);
      });
  }

  // 错误映射：**唯一实现**在 v2/error-text.js（window.v2err），此处只做别名。
  var describeError = (typeof window !== 'undefined' && window.v2err) ? window.v2err.info : function () { throw new Error('v2err not loaded: error-text.js must load before view scripts'); };

  /** 强制刷新（清卷状态缓存）后重载列表；可针对当前卷。 */
  /**
   * pollRefresh 轮询异步刷新状态，结束后刷新列表。
   *
   * 实现已抽到 `v2/refresh.js`（唯一实现）—— 文件页与控制台的「刷新卷」共用同一套轮询语义，
   * 避免两处各自超时/文案/上限漂移。
   */
  function pollRefresh(vol, doneMsg) {
    var R = (typeof window !== 'undefined') ? window.v2refresh : null;
    if (!R || !R.poll) {
      // 模块未加载时退化：直接把服务端 message 提示出来（不编造"已完成"）。
      if (window.v2toast) { window.v2toast('ok', doneMsg || '已触发卷索引重建'); }
      load();
      return Promise.resolve();
    }
    return R.poll(vol, doneMsg).then(function () { load(); })
      .catch(function (e) {
        if (window.v2toast) { window.v2toast('bad', (e && e.message) || String(e)); }
        load();
      });
  }

  function forceRefresh() {
    var api = window.v2api;
    if (!api) { return; }
    var btn = el('v2-vol-refresh');
    // busy 态：大卷重建期间按钮不可重复点（服务端同卷单飞，但重复点会让人以为"没生效"）。
    var restore = (window.v2inflight && window.v2inflight.enter) ? window.v2inflight.enter(btn, '刷新中…') : function () {};
    var q = state.volume ? ('?volume=' + encodeURIComponent(state.volume) + '&async=true') : '';
    api.request('POST', '/api/volumes/refresh' + q).then(function (resp) {
      var accepted = resp.status === 202;
      return resp.text().then(function (txt) {
        var body = {};
        try { body = txt ? JSON.parse(txt) : {}; } catch (e) { body = {}; }
        // 选定具体卷时**总是**轮询状态（不靠 202 判定控制流）：异步重建第一次查询就是
        // running=false ⇒ 立即结束；本地卷（同步、毫秒级）也只多一次 GET。少一个分支少一类漂移。
        if (state.volume) {
          if (window.v2toast && accepted) {
            window.v2toast('ok', '已开始后台重建卷索引（可离开本页，完成后自动刷新）');
          }
          return pollRefresh(state.volume, body && body.message);
        }
        if (window.v2toast) { window.v2toast('ok', (body && body.message) || '已刷新卷状态'); }
        load();
      });
    }).catch(function (e) {
      if (window.v2toast) { window.v2toast('bad', describeError(e, '刷新').text); }
    }).then(function () { restore(); });
  }

  /**
   * **写操作入口门禁**：必须有具体卷才允许上传 / 新建目录。
   *
   * 「全部卷」是多卷聚合视图（同一目录下多卷条目混排）⇒ 服务端按 placement 选卷：
   *   - 上传：`routeUploadAuto` 依序双预留，落哪张卷不可预期；
   *   - 建目录：不带 `?volume=` 时按 prefer-default 选首个视图卷
   *     （`TestMkdir_NoVolumeLandsOnFirstViewVolume` 锁定该既有语义）。
   * 用户看到的是聚合结果 ⇒ 切卷过滤后新建的东西就"消失"了。故聚合视图禁用这两个写入口并说明理由。
   */
  function syncUploadGate() {
    var ok = f.canUploadTo(state.volume);
    var reason = '请先在右上角选择具体卷（「全部卷」是多卷聚合视图，无法确定目标卷）';
    // 触发器是**按钮**（`<label for>` 不可聚焦 ⇒ 键盘用户无法上传，2026-12-13 实测）。
    // 禁用态用 `aria-disabled`（不是原生 disabled）：原生 disabled 会把按钮移出 Tab，
    // 读屏用户就听不到「为什么不能上传」。
    var trigger = el('v2-upload-open');
    var input = el('v2-upload-input');
    if (trigger) {
      trigger.setAttribute('aria-disabled', ok ? 'false' : 'true');
      trigger.classList.toggle('is-disabled', !ok);
      trigger.title = ok ? '' : reason;
    }
    if (input) { input.disabled = !ok; }
    // 新建目录同一条纪律（不带 volume 会落默认卷）。
    var mk = el('v2-mkdir');
    if (mk) {
      mk.setAttribute('aria-disabled', ok ? 'false' : 'true');
      mk.classList.toggle('is-disabled', !ok);
      mk.title = ok ? '' : reason;
    }
  }

  /**
   * syncVolumeChrome 把「当前卷」同步到副标题与面包屑根段：
   * 选中具体卷 ⇒ `文件 / <卷>`（卷名是数据，不翻译）；全部卷 ⇒ 词典静态文案（可随语言切换）。
   * 面包屑根段同理（否则不同卷的同名子目录看起来完全一样）。
   */
  function syncVolumeChrome() {
    var sub = el('v2-subtitle');
    if (sub && (!sub.dataset.route || sub.dataset.route === 'files')) {
      if (state.volume) {
        document.dispatchEvent(new CustomEvent('v2:subtitle', { detail: { route: 'files', text: '/ ' + state.volume } }));
      } else {
        var I = (typeof window !== 'undefined') ? window.v2i18n : null;
        sub.textContent = (I && I.t) ? (I.t('subtitle.files') || '/ 全部卷') : '/ 全部卷';
        delete sub.dataset.dynamic;
      }
    }
    renderCrumbs(state.subdir);
  }

  function loadVolumes() {
    var sel = el('v2-volume');
    var api = window.v2api;
    if (!sel || !api) { return; }
    api.json('GET', '/api/volumes').then(function (body) {
      var vols = (body && body.volumes) || [];
      sel.textContent = '';
      var all = document.createElement('option');
      all.value = ''; all.textContent = '全部卷';
      sel.appendChild(all);
      vols.forEach(function (v) {
        if (!v || !v.name) { return; }
        var o = document.createElement('option');
        o.value = v.name; o.textContent = v.name;
        sel.appendChild(o);
      });
      state.knownVolumes = vols.filter(function (v) { return v && v.name; }).map(function (v) { return v.name; });
      var prevVolume = state.volume;
      var hashVol = volumeFromHash();
      var invalidHashVol = '';
      if (hashVol) {
        if (state.knownVolumes.indexOf(hashVol) >= 0) {
          // URL 显式指定卷：优先于 localStorage；深链打开不覆盖用户本地保存偏好。
          state.volume = hashVol;
          state.explicitVolume = true;
        } else {
          invalidHashVol = hashVol;
          state.explicitVolume = false;
          state.volume = '';
        }
      } else {
        state.explicitVolume = false;
        state.volume = '';
      }
      if (!state.explicitVolume) {
        var stored = savedVolumeValue();
        // 已保存卷可能已被删除/改名 ⇒ 不得把不存在的卷名继续当当前卷（否则上传/列表
        // 都会指向无效目标）；回落聚合视图，单卷部署由下方单卷自选兜底。
        if (stored && state.knownVolumes.indexOf(stored) < 0) {
          stored = '';
          rememberVolume('');
        }
        state.volume = stored;
        // 只有一个卷时「全部卷」与它等价 ⇒ 自动选中它，避免单卷部署（最常见）无法上传。
        // 多卷才是真聚合视图（上传目标不可预期 ⇒ 禁用，由用户显式选卷）。
        if (!state.volume && vols.length === 1) {
          state.volume = vols[0].name;
          rememberVolume(state.volume);
        }
      }
      if (invalidHashVol) {
        toastTemplate('warn', '指定的卷不存在：{{name}}', { name: invalidHashVol });
        try { history.replaceState(null, '', hashForSubdir(subdirFromHash(), state.query, previewFromHash())); } catch (e) { /* file:// */ }
      }
      sel.value = state.volume;
      syncUploadGate();
      syncVolumeChrome();
      // 首屏 load() 先于卷清单一同发出（此时 state.volume 还是空串 ⇒ 列表是默认/聚合内容）；
      // 异步恢复 localStorage 保存卷后必须按该卷重载一次，否则卷选择框/标题显示 X、
      // 表格却仍是别的卷的文件（2026-12-19 实测刷新后卷与列表错配）。
      if (state.booted && state.volume !== prevVolume) { load(); }
      // 卷异步到达 ⇒ 重算空态：列表与卷两个请求并行竞速，列表先返回时「上传 / 新建目录」按钮
      // 会被判为 hidden（见 applyEmptyState 注释）。仅在**当前正显示空态**时重算 —— 否则会覆盖
      // 错误/截断提示，也会在列表尚未返回时闪出假空态（列表若仍在途，它自己的回包会重算）。
      if (lastStateKind === 'empty') { applyEmptyState(); }
    }).catch(function () { /* 列表仍可用，仅无卷过滤 */ });
  }

  /** 读排序偏好（非法/缺失 ⇒ name/asc）。 */
  function readSort() {
    try { return f.normalizeSort(JSON.parse(localStorage.getItem(SORT_KEY) || '{}')); }
    catch (e) { return f.normalizeSort(null); }
  }

  /** 写排序偏好（隐私模式/配额失败静默忽略——排序不是关键路径）。 */
  function writeSort() {
    try { localStorage.setItem(SORT_KEY, JSON.stringify({ sort: state.sort, order: state.order })); }
    catch (e) { /* 忽略 */ }
  }

  function applySort(field) {
    var next = f.nextSort({ sort: state.sort, order: state.order }, field);
    state.sort = next.sort;
    state.order = next.order;
    writeSort();
    state.resetScroll = true;
    // 排序是「整块内容替换」：列表顺序变了、`aria-sort` 也变了，但**没有任何播报**时
    // 读屏用户按 Enter 后听不到任何变化（实测 2026-12-12）⇒ 明确播报当前排序。
    var COL = { name: '名称', size: '大小', time: '修改时间' };
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    var col = COL[field] || field || '';
    // 列名要**先按当前语言翻译**再填进模板：英文模式下 `tp('已按{{col}}升序排序')` 只翻译整句，
    // 占位符里的中文列名会原样留下（「Sorted by 大小」）。
    if (I && I.tp) { col = I.tp(col); }
    var tpl = next.order === 'desc' ? '已按{{col}}降序排序' : '已按{{col}}升序排序';
    var dom = (typeof window !== 'undefined') ? window.v2dom : null;
    if (dom && dom.announce) { dom.announce((I && I.tp) ? I.tp(tpl, { col: col }) : tpl); }
    load();
  }

  function init() {
    // 深链 `?volume=` 在首个 load() 前就生效（不让首屏先用错卷/聚合请求再重载一次）。
    var initialHashVolume = volumeFromHash();
    if (initialHashVolume) {
      state.volume = initialHashVolume;
      state.explicitVolume = true;
    }
    // 语言切换后重算表头 aria-label/title（它们是**动态文案**，applyAttrs 只处理静态 data-i18n-*）。
    if (typeof window !== 'undefined') { window.addEventListener('v2:lang', renderSortMarks); }
    // 面包屑的「全部卷」与折叠按钮文案随语言变 ⇒ 切语言必须重渲染（否则停在旧语言，
    // 实测英→中往返时面包屑仍显示英文，正文长度对不上）。
    if (typeof window !== 'undefined') {
      window.addEventListener('v2:lang', function () { renderCrumbs(state.subdir); });
    }
    // 恢复上次排序（视图偏好，跨刷新保留）。
    var saved = readSort();
    state.sort = saved.sort;
    state.order = saved.order;
    // 表头的动态 aria-label/title 必须**首屏就位**：此前只在数据渲染后调用，
    // 首帧读屏拿到的是 HTML 里写死的「按大小排序」（不说明按下去会怎样，也不随语言变）。
    renderSortMarks();

    Array.prototype.forEach.call(document.querySelectorAll('th.sortable'), function (th) {
      var field = th.getAttribute('data-sort');
      th.addEventListener('click', function () { applySort(field); });
      th.addEventListener('keydown', function (e) {
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); applySort(field); }
      });
    });
    var more = el('v2-load-more');
    if (more) {
      more.addEventListener('click', function () {
        if (state.loading) { return; }
        // 按钮在加载完成后会**隐藏**（没有更多了）⇒ 焦点会掉到 <body>。
        // 键盘用户按 Enter 后位置丢失（要从页首重新 Tab）。记下「新数据起始索引」，
        // 追加完成后把焦点放到**新加载的第一行**（2026-12-13 实测）。
        state.focusAfterAppend = (document.activeElement === more) ? state.files.length : null;
        state.offset += state.limit;
        load(false);
      });
    }

    var refresh = el('v2-refresh');
    if (refresh) { refresh.addEventListener('click', function () { load(); }); }
    // 失败横幅里的原地重试：不重跑整页初始化（那会再打一次同样失败的卷状态请求）。
    var retry = el('v2-files-retry');
    if (retry) { retry.addEventListener('click', function () { load(); }); }
    var volRefresh = el('v2-vol-refresh');
    if (volRefresh) { volRefresh.addEventListener('click', forceRefresh); }
    // 搜索 0 匹配的「重建索引并重试」：复用同一条重建路径（forceRefresh 结束会 load()，
    // 搜索词仍在 state.query ⇒ 自动重搜），避免用户以为文件丢了。
    var reindex = el('v2-files-reindex');
    if (reindex) { reindex.addEventListener('click', forceRefresh); }

    var vol = el('v2-volume');
    if (vol) {
      vol.addEventListener('change', function () {
        state.volume = vol.value;
        // 用户手动选卷 ⇒ 把卷写进 URL（自包含链接）+ 本地偏好；选「全部卷」则不带 volume。
        state.explicitVolume = !!state.volume;
        // 切卷 = 换视图：选中项已不可见，必须清空（否则批量操作会作用到另一张卷的文件）。
        state.selected = Object.create(null);
        rememberVolume(state.volume);
        syncUploadGate();
        syncVolumeChrome();
        // 切卷：跳回该卷上次目录（root 时清 hash 子路径）。
        window.__v2volSwitch = true;
        var target = subdirForVolume(state.volume);
        try { history.replaceState(null, '', hashForSubdir(target)); } catch (e) { /* 忽略 */ }
        load();
      });
    }
    var search = el('v2-search');
    var searchBtn = el('v2-search-btn');
    var searchClear = el('v2-search-clear');
    function runSearch() {
      state.query = ((search && search.value) || '').trim();
      if (searchClear) { searchClear.hidden = !state.query; }
      state.resetScroll = true;
      syncSearchHash();   // 搜索词入 URL：刷新/复制链接/回退都还过滤得住
      load();
    }
    if (search) {
      search.addEventListener('keydown', function (e) {
        if (e.key === 'Enter') { e.preventDefault(); runSearch(); return; }
        // Esc：有内容 ⇒ 清空并重载；已空 ⇒ 退出输入框（键盘用户的通用期待，2026-12-07）。
        // 此前 Esc 在搜索框里**什么也不做**（全局处理器把它当 typing 让出），只能手动全选删除。
        if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          if (search.value) {
            search.value = '';
            runSearch();
          } else {
            search.blur();
          }
        }
      });
    }
    if (searchBtn) { searchBtn.addEventListener('click', runSearch); }
    if (searchClear) {
      searchClear.addEventListener('click', function () {
        if (search) { search.value = ''; }
        runSearch();
      });
    }
    loadVolumes();
    // 卷集合在**别的视图**里变化（系统→卷：创建/删除用户卷）时立即刷新本页的卷下拉：
    // 下拉只在 init 时拉一次 ⇒ 不刷新就“创建成功但文件页选不到/无法上传”。
    document.addEventListener('v2:volumes', loadVolumes);
    // 切回文件页时壳层会把副标题重置为静态「全部卷」⇒ 重新按当前卷写回。
    window.addEventListener('hashchange', function () {
      if (location.hash.indexOf('#/files') === 0) { syncVolumeChrome(); }
    });

    var body = el('v2-file-body');
    if (body) {
      body.addEventListener('click', function (e) {
        var pv = e.target.closest('[data-preview]');
        if (pv && window.v2preview) { e.preventDefault(); window.v2preview.open(pv.getAttribute('data-preview')); }
      });
      body.addEventListener('change', function (e) {
        var cb = e.target.closest('.cb');
        if (!cb) { return; }
        var name = cb.getAttribute('data-name');
        if (cb.checked) { state.selected[name] = true; } else { delete state.selected[name]; }
        syncSelection();
      });
    }
    var selClear = el('v2-sel-clear');
    if (selClear) {
      selClear.addEventListener('click', function () {
        state.selected = Object.create(null);
        Array.prototype.forEach.call(document.querySelectorAll('#v2-file-body .cb'), function (cb) {
          cb.checked = false;
        });
        var allBox = el('v2-select-all');
        if (allBox) { allBox.checked = false; }
        syncSelection();
      });
    }
    var all = el('v2-select-all');
    if (all) {
      all.addEventListener('change', function () {
        if (all.checked && state.hasMore && window.v2toast) {
          // 静默只选已加载部分是「假全选」：明确告知范围（数字见 #v2-count 与「加载更多」提示）。
          window.v2toast('warn', '只选中已加载的文件；点「加载更多」可扩大范围');
        }
        state.selected = Object.create(null);
        Array.prototype.forEach.call(document.querySelectorAll('#v2-file-body .cb'), function (cb) {
          cb.checked = all.checked;
          if (all.checked) { state.selected[cb.getAttribute('data-name')] = true; }
        });
        syncSelection();
      });
    }

    window.addEventListener('hashchange', function () {
      if (window.location.hash.indexOf('#/files') === 0) { load(); }
    });
    load();
  }

  window.v2filesView = {
    load: load,
    state: state,
    subdir: function () { return state.subdir; },
    subdirFromHash: subdirFromHash,
    syncPreviewHash: syncPreviewHash,
    volume: function () { return state.volume; },
    search: function () { return state.query; },
    selected: function () { return Object.keys(state.selected); },
    /** refocus 下一次渲染完成后把焦点放回列表（行内动作后调用，避免焦点落到 body）。 */
    refocus: function () { state.refocus = true; },
    file: function (name) {
      for (var i = 0; i < state.files.length; i += 1) {
        if (state.files[i].name === name) { return state.files[i]; }
      }
      return null;
    },
    rowInfo: function (name) {
      var tr = document.querySelector('#v2-file-body tr[data-name="' + String(name).replace(/"/g, '\\"') + '"]');
      if (!tr) { return null; }
      return {
        name: name,
        isDir: tr.getAttribute('data-dir') === '1',
        checksum: tr.getAttribute('data-checksum') || '',
        volume: tr.getAttribute('data-volume') || ''
      };
    }
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
