// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache-pools.js —— 「远程卷本地缓存」Web UI 缓存池管理页装配（DOM 装配层）。
//
// 纯函数层（文本格式化/归一化）已抽到 `cache-pools-format.js`（2026-12-18）：本文件只保留
// DOM 装配，并在 `init` 前从 `window.cachePoolsFormat`（或 `require('./cache-pools-format.js')`）
// 取回纯函数。加载顺序：cache-pools-format.js 必须在本文件之前（见 v2/index.html）。
//
// 数据源（服务端任务 17 的运维面，docs/api.md）：
//   GET  /api/cache/pools                 池/盘用量、条目数、awaiting_upload 积压
//   GET  /api/cache/volumes/{name}        单卷按状态分桶的条目/字节 + awaiting_upload 原因
//   POST /api/cache/purge                 按卷清空（默认拒绝丢弃 awaiting_upload，force=true 才丢）
//   PUT  /api/volumes/{name}/settings/cache  卷级开关（复用通用卷设置分区）
//
// 设计约定（与 web/static 根下既有纯函数模块一致）：
//   - 本文件是 classic script（无 import/export）：浏览器挂全局 `cachePools`（把纯函数层与
//     DOM 装配合并为同一发布点），Node 侧同时写入 `globalThis.cachePools` 并经 `module.exports`
//     供 `node --test`（测试用 ESM 命名导入）。消费脚本只读全局 `cachePools` 即可——**不要**
//     再各自写 `typeof cachePools/require(...)` 的解析胶水（本文件是唯一发布点）。
//   - 文本格式化/归一化全部是纯函数（无 DOM、无网络，见 cache-pools-format.js），
//     DOM 装配集中在 init/load/render。
//   - 中文文案；命中率只在服务端给出 hits/misses 时渲染，**不伪造**（当前 HTTP 面未暴露，
//     百分比恒来自 /metrics；UI 显示「—」并指向 /metrics）。
//   - `formatCacheBytes`（二进制 KiB 档）与旧模块的 `formatSize`（十进制 GB 档）**用途不同、
//     不可混用**：前者用于缓存池/条目等运维数值（与 /metrics 的字节口径一致），后者用于卷容量
//     等旧页面展示；同一页面内混用会出现「1 GiB」与「1.07 GB」并存。新增缓存相关展示一律用本文件。

'use strict';

(function () {
  'use strict';

  // 纯函数层：唯一实现 cache-pools-format.js（纯函数与 DOM 装配分离）。
  var F = (typeof window !== 'undefined' && window.cachePoolsFormat)
    ? window.cachePoolsFormat
    : (typeof require === 'function' ? require('./cache-pools-format.js') : {});
  var num = F.num;
  var formatCacheBytes = F.formatCacheBytes;
  var formatCacheHitRate = F.formatCacheHitRate;
  var formatCacheUsage = F.formatCacheUsage;
  var fmtNanos = F.fmtNanos;
  var formatPoolOps = F.formatPoolOps;
  var poolUsagePct = F.poolUsagePct;
  var normalizeStorage = F.normalizeStorage;
  var normalizePools = F.normalizePools;
  var formatPoolVolumes = F.formatPoolVolumes;
  var normalizePoolConfig = F.normalizePoolConfig;
  var formatPoolPersisted = F.formatPoolPersisted;
  var formatPoolConfigLine = F.formatPoolConfigLine;
  var formatUnresolvedReasons = F.formatUnresolvedReasons;
  var formatStorageText = F.formatStorageText;
  var parseRemoteCacheCounters = F.parseRemoteCacheCounters;
  var formatRemoteCacheHitLine = F.formatRemoteCacheHitLine;
  var localOnlyReasonText = F.localOnlyReasonText;
  var formatCacheVolumeStats = F.formatCacheVolumeStats;
  var cacheSourceLabel = F.cacheSourceLabel;
  var cacheBaselineText = F.cacheBaselineText;
  var cacheExtraText = F.cacheExtraText;
  var cachePurgeConfirmMessage = F.cachePurgeConfirmMessage;
  var cachePurgeForceConfirmMessage = F.cachePurgeForceConfirmMessage;
  var poolUsageSnippet = F.poolUsageSnippet;
  var formatEntryState = F.formatEntryState;
  var buildEntriesQuery = F.buildEntriesQuery;
  var buildContentQuery = F.buildContentQuery;
  var clampEntryRange = F.clampEntryRange;
  var stepEntryOffset = F.stepEntryOffset;
  var formatHexDump = F.formatHexDump;
  var hexOffset = F.hexOffset;
  var padRight = F.padRight;
  var poolDeletable = F.poolDeletable;
  var buildPoolCreatePayload = F.buildPoolCreatePayload;

  var API = {
    formatCacheBytes: formatCacheBytes,
    formatCacheUsage: formatCacheUsage,
    formatCacheHitRate: formatCacheHitRate,
    formatPoolOps: formatPoolOps,
    formatPoolVolumes: formatPoolVolumes,
    formatUnresolvedReasons: formatUnresolvedReasons,
    applyCanManage: applyCanManage,
    renderDisabledPools: renderDisabledPools,
    normalizePoolConfig: normalizePoolConfig,
    formatPoolPersisted: formatPoolPersisted,
    formatPoolConfigLine: formatPoolConfigLine,
    normalizePools: normalizePools,
    poolUsagePct: poolUsagePct,
    formatStorageText: formatStorageText,
    parseRemoteCacheCounters: parseRemoteCacheCounters,
    formatRemoteCacheHitLine: formatRemoteCacheHitLine,
    localOnlyReasonText: localOnlyReasonText,
    formatCacheVolumeStats: formatCacheVolumeStats,
    cacheSourceLabel: cacheSourceLabel,
    cacheBaselineText: cacheBaselineText,
    cacheExtraText: cacheExtraText,
    cachePurgeConfirmMessage: cachePurgeConfirmMessage,
    cachePurgeForceConfirmMessage: cachePurgeForceConfirmMessage,
    formatEntryState: formatEntryState,
    buildEntriesQuery: buildEntriesQuery,
    buildContentQuery: buildContentQuery,
    clampEntryRange: clampEntryRange,
    stepEntryOffset: stepEntryOffset,
    formatHexDump: formatHexDump,
    poolDeletable: poolDeletable,
    buildPoolCreatePayload: buildPoolCreatePayload,
    init: init,
    load: load,
  };

  // ---- DOM 装配：控制台「缓存池」分区（纯函数之外的部分；Node 下不执行）----

  /** T 词条查询（`v2i18n` 可能未加载 ⇒ 回落中文原文）。 */
  function T(key) {
    return (typeof window !== 'undefined' && window.v2i18n) ? window.v2i18n.t(key) : key;
  }

  /** copyText 复制到剪贴板（复用 `v2copy` 唯一实现；未装配时静默失败不崩）。 */
  /**
   * makeActivatable 让**非按钮**的可点击元素也能用键盘操作。
   *
   * 背景（2026-12-05）：v1 老 UI 里「点击复制完整路径」的单元格只是 <td> + click 监听 ——
   * 既不聚焦也不响应 Enter，键盘用户无法复制路径（运维高频动作）。三要素缺一不可：
   * `tabIndex=0`（可聚焦）、`role="button"`（读屏宣告语义）、`keydown`（Enter/空格）。
   * 空格必须 `preventDefault()`，否则会滚动页面。
   */
  function makeActivatable(node, activate) {
    if (!node || typeof activate !== 'function') { return node; }
    node.tabIndex = 0;
    node.setAttribute('role', 'button');
    node.addEventListener('keydown', function (ev) {
      if (!ev) { return; }
      if (ev.key === 'Enter' || ev.key === ' ' || ev.key === 'Spacebar') {
        ev.preventDefault();
        activate(ev);
      }
    });
    return node;
  }

  function copyText(text) {
    if (typeof window === 'undefined' || !window.v2copy || !window.v2copy.text) { return; }
    window.v2copy.text(String(text || ''));
  }

  function el(id) { return typeof document === 'undefined' ? null : document.getElementById(id); }

  function banner(text, kind) {
    var box = el('v2-cp-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function api() { return typeof window === 'undefined' ? null : window.v2api; }

  // canManage 由服务端 `GET /api/cache/pools` 的 `can_manage` 权威给出（= 当前角色 admin）。
  // 条目/文件/删池/清空均 admin 专属（handler 内 role 门），非 admin 不得渲染入口——
  // 否则用户点下去只会拿到 403（2026-12-11 实测：按钮存在但接口恒 403）。
  var canManage = false;

  /** showPoolUsage 展示「绑定到卷」的配置片段（只读模态 + 复制；Esc/遮罩/关闭均可退出）。 */
  function showPoolUsage(name) {
    if (typeof document === 'undefined') { return; }
    var prevFocus = document.activeElement;
    var back = document.createElement('div');
    back.className = 'modal-backdrop';
    back.innerHTML = '<div class="modal" role="dialog" aria-modal="true" aria-label="绑定到卷（配置片段）">' +
      '<h3>绑定到卷（配置片段）</h3>' +
      '<p class="muted" style="font-size:12px;margin:4px 0 8px">把以下内容合并到 sproxy.yaml 对应卷的 extra 下，重启服务后生效。</p>' +
      '<pre class="mono" style="white-space:pre-wrap;user-select:all;padding:10px;background:var(--bg-hover,#f5f5f5);' +
      'border-radius:6px;font-size:12px;overflow:auto;margin:0 0 10px"></pre>' +
      '<div class="modal-actions"><button type="button" class="btn" data-usage="copy">复制</button>' +
      '<button type="button" class="btn btn-primary" data-usage="close">关闭</button></div></div>';
    back.querySelector('pre').textContent = poolUsageSnippet(name);
    var close = function () {
      document.removeEventListener('keydown', onEsc);
      if (back.parentNode) { back.parentNode.removeChild(back); }
      if (prevFocus && prevFocus.focus) { try { prevFocus.focus(); } catch (e) { /* 忽略 */ } }
    };
    var onEsc = function (e) { if (e.key === 'Escape') { e.preventDefault(); close(); } };
    document.addEventListener('keydown', onEsc);
    back.addEventListener('click', function (e) {
      if (e.target === back || (e.target && e.target.getAttribute('data-usage') === 'close')) { close(); return; }
      if (e.target && e.target.getAttribute('data-usage') === 'copy') {
        var snippet = poolUsageSnippet(name);
        var btn = e.target;
        var done = function () { btn.textContent = '已复制'; setTimeout(function () { if (btn) { btn.textContent = '复制'; } }, 1200); };
        if (typeof window !== 'undefined' && window.v2copy && window.v2copy.text) {
          window.v2copy.text(snippet);
          done();
          return;
        }
        if (typeof navigator !== 'undefined' && navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(snippet).then(done, function () { /* 忽略 */ });
          return;
        }
        var pre = back.querySelector('pre');
        try {
          var range = document.createRange(); range.selectNodeContents(pre);
          var sel = window.getSelection(); if (sel) { sel.removeAllRanges(); sel.addRange(range); }
        } catch (err) { /* 忽略 */ }
      }
    });
    document.body.appendChild(back);
    var closeBtn = back.querySelector('[data-usage=close]');
    if (closeBtn) { closeBtn.focus(); }
  }

  function render(pools) {
    var tbody = el('v2-cp-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    pools.forEach(function (p) {
      var tr = document.createElement('tr');
      var name = document.createElement('td'); name.className = 'mono'; name.textContent = p.name;
      // 持久化来源：用户实测反馈「UI 创建的池重启后好像没了」——现在恢复已修，这里显式标注
      // 来源，让运维不用猜（ui ⇒ 重启自动恢复；yaml ⇒ 改配置文件）。
      var persistText = formatPoolPersisted(p.config);
      if (persistText) {
        var persistDiv = document.createElement('div');
        persistDiv.className = 'muted';
        persistDiv.style.fontSize = '10.5px';
        persistDiv.style.marginTop = '2px';
        persistDiv.textContent = persistText;
        name.appendChild(persistDiv);
      }
      var volLine = formatPoolVolumes(p.volumes);
      if (volLine) {
        var volDiv = document.createElement('div');
        volDiv.className = 'muted';
        volDiv.style.fontSize = '10.5px';
        volDiv.textContent = volLine;
        name.appendChild(volDiv);
      }
      var cfgLine = formatPoolConfigLine(p.config);
      if (cfgLine) {
        var cfgDiv = document.createElement('div');
        cfgDiv.className = 'muted';
        cfgDiv.style.fontSize = '10.5px';
        cfgDiv.textContent = cfgLine;
        name.appendChild(cfgDiv);
      }
      tr.appendChild(name);

      var usage = document.createElement('td');
      var pct = poolUsagePct(p);
      var bar = document.createElement('div');
      bar.className = 'bar' + (pct != null && pct >= 90 ? ' bad' : '');
      var fill = document.createElement('i');
      fill.style.width = (pct == null ? 0 : pct) + '%';
      bar.appendChild(fill);
      var txt = document.createElement('div');
      txt.className = 'muted'; txt.style.fontSize = '11px';
      // hits/misses 来自 `GET /api/cache/pools`（#1403 起暴露）；不传就永远算不出命中率
      // （此前这里只传 used/max ⇒ 池卡片上的命中率恒定不显示，等于该字段白暴露）。
      txt.textContent = formatCacheUsage({ used: p.used, max: p.capacity, hits: p.hits, misses: p.misses });
      usage.appendChild(bar);
      usage.appendChild(txt);
      tr.appendChild(usage);

      var entries = document.createElement('td'); entries.className = 'r num'; entries.textContent = String(p.entries);
      tr.appendChild(entries);
      var localOnly = document.createElement('td'); localOnly.className = 'r num'; localOnly.textContent = String(p.localOnly);
      tr.appendChild(localOnly);

      var disks = document.createElement('td');
      disks.className = 'muted';
      disks.style.fontSize = '11px';
      if (p.storages.length === 0) {
        disks.textContent = '—';
      } else {
        p.storages.forEach(function (s) {
          var line = document.createElement('div');
          line.className = 'mono';
          line.textContent = formatStorageText(s);
          disks.appendChild(line);
        });
      }
      // 性能观测（落盘/淘汰/核对的次数与峰值耗时）：服务端一直暴露、此前无人展示。
      var opsLine = formatPoolOps(p.ops);
      if (opsLine) {
        var opsDiv = document.createElement('div');
        opsDiv.className = 'muted';
        opsDiv.style.fontSize = '10.5px';
        opsDiv.style.marginTop = '2px';
        opsDiv.textContent = opsLine;
        disks.appendChild(opsDiv);
      }
      tr.appendChild(disks);

      var ops = document.createElement('td');
      var usageBtn = document.createElement('button');
      usageBtn.className = 'btn'; usageBtn.type = 'button'; usageBtn.textContent = '用法';
      usageBtn.title = '如何把该池绑定到卷（可复制配置片段）';
      usageBtn.addEventListener('click', function () { showPoolUsage(p.name); });
      ops.appendChild(usageBtn);
      if (canManage) {
        var filesBtn = document.createElement('button');
        filesBtn.className = 'btn'; filesBtn.type = 'button'; filesBtn.textContent = '文件';
        filesBtn.style.marginLeft = '6px';
        filesBtn.addEventListener('click', function () { openFiles(p.name); });
        ops.appendChild(filesBtn);
        var view = document.createElement('button');
        view.className = 'btn'; view.type = 'button'; view.textContent = '条目';
        view.style.marginLeft = '6px';
        view.addEventListener('click', function () { openEntries(p.name); });
        ops.appendChild(view);
      } else {
        var ro = document.createElement('span');
        ro.className = 'muted';
        ro.style.fontSize = '10.5px';
        ro.style.marginLeft = '6px';
        ro.textContent = '需管理员';
        ro.title = '条目/文件/删除池需要管理员权限';
        ops.appendChild(ro);
      }
      if (canManage && poolDeletable(p)) {
        var del = document.createElement('button');
        del.className = 'btn btn-danger'; del.type = 'button'; del.textContent = '删除';
        del.style.marginLeft = '6px';
        del.addEventListener('click', function () { deletePool(p); });
        ops.appendChild(del);
      } else {
        var hint = document.createElement('span');
        hint.className = 'muted'; hint.style.fontSize = '10.5px'; hint.style.marginLeft = '6px';
        hint.textContent = '配置文件声明';
        ops.appendChild(hint);
      }
      tr.appendChild(ops);
      tbody.appendChild(tr);
    });
    var empty = el('v2-cp-empty');
    if (empty) { empty.hidden = pools.length > 0; }
    applyListRefocus();
  }

  function load() {
    var a = api();
    if (!a) { return Promise.resolve(); }
    banner('');
    loadHitLine();
    return a.json('GET', '/api/cache/pools')
      .then(function (body) {
        // can_manage 由服务端权威给出（前端拿不到当前角色）：非 admin 藏掉「新建」入口，
        // 否则用户会完整填完表单才被 403。
        applyCanManage(body && body.can_manage === true);
        renderDisabledPools(body && body.disabled);
        render(normalizePools(body));
      })
      .catch(function (e) {
        // 失败只显 banner：不 render([])，否则刷新失败会把已渲染的池表清空并显示「没有缓存池」
        // （把服务端故障伪装成「未配置」）。
        banner('缓存池列表读取失败：' + (e && e.message ? e.message : e), 'warn');
      });
  }

  /**
   * 渲染「配置了但装配失败」的池（服务端 `disabled[]`）。
   *
   * 这些池**不在池表里**（没有运行时实例）⇒ 不单独显示的话，运维改了 `cache_pools` 只会看到
   * 「没有缓存池」，只能翻启动日志找原因（日志可能已轮转）。
   */
  function renderDisabledPools(list) {
    var box = el('v2-cp-disabled');
    if (!box) { return; }
    var items = Array.isArray(list) ? list.filter(Boolean) : [];
    box.textContent = '';
    if (items.length === 0) { box.hidden = true; return; }
    box.hidden = false;
    items.forEach(function (d) {
      var line = document.createElement('div');
      line.className = 'mono fs-xs';
      line.textContent = String(d.name || '') + '：（已禁用，未生效）' + String(d.reason || '');
      box.appendChild(line);
    });
  }

  /**
   * 按「是否可管理」切换管理入口：非 admin 隐藏「新建缓存池」并给出只读说明。
   *
   * 只隐藏按钮不改数据：`GET /api/cache/pools` 对 reader 开放（存根仍可见），
   * 但 `POST|DELETE`、条目删除是 admin 专属。
   */
  function applyCanManage(can) {
    canManage = can === true;
    var btn = el('v2-cp-new');
    if (btn) { btn.hidden = !can; }
    var note = el('v2-cp-ro-note');
    if (note) {
      note.hidden = can;
      note.textContent = can ? '' : '只读：需要管理员才能创建/删除缓存池、清空缓存与查看条目内容。';
    }
    if (!can) {
      var box = el('v2-cp-create-box');
      if (box) { box.hidden = true; }
    }
  }

  /** 从 /metrics 取全局命中/未命中计数（失败静默降级为「—」，不影响池表）。 */
  function loadHitLine() {
    var box = el('v2-cp-hit');
    if (!box || typeof fetch !== 'function') { return; }
    fetch('/metrics').then(function (resp) {
      if (!resp.ok) { throw new Error('HTTP ' + resp.status); }
      return resp.text();
    }).then(function (text) {
      box.textContent = formatRemoteCacheHitLine(parseRemoteCacheCounters(text));
    }).catch(function () {
      box.textContent = formatRemoteCacheHitLine(null);
    });
  }


  /**
   * renderGridRanges 渲染「已缓存 / 未缓存区间」摘要（纯展示，数据来自当前网格）。
   *
   * 判据与 CLI `cache grid --missing-only/--missing-min` 一致（`progress-grid.js` 的
   * `pgMissingRanges`）：默认过滤 4 MiB 以下碎片，最多 8 段；勾选「只看缺失」隐藏已缓存摘要。
   * 「已缓存区间」用 `pgCachedSpans`（**实际字节段**，含 refs 精确区间），不用按整格合并的
   * `pgMergeSpans(cells,true)` —— 后者会把 partial 格的未填充部分也算成已缓存，
   * 与「未缓存区间」自相矛盾（2026-12-02 生产实测）。
   */
  function renderGridRanges() {
    var box = el('v2-cp-grid-ranges');
    var p = pg();
    if (!box || !p || !filesState.grid) { return; }
    var cells = filesState.grid.cells || [];
    // checkbox 的唯一判据是 `.checked`（`.value` 恒为 "on"，与勾选状态无关）。
    var onlyBox = el('v2-cp-grid-missing-only');
    var onlyMissing = !!(onlyBox && onlyBox.checked);
    var minBytes = Number(valueOf('v2-cp-grid-missing-min'));
    if (!isFinite(minBytes) || minBytes < 0) { minBytes = 4194304; }
    box.textContent = '';

    if (!onlyMissing) {
      var cached = p.pgCachedSpans(cells, filesState.grid.spans);
      if (cached.length > 0) {
        var line = document.createElement('div');
        line.style.marginBottom = '4px';
        var shown = cached.slice(0, 6).map(p.pgSpanText).join('，');
        line.textContent = '已缓存区间：' + shown + (cached.length > 6 ? '，…共 ' + cached.length + ' 段' : '');
        box.appendChild(line);
      }
    }
    var miss = p.pgMissingRanges(cells, minBytes, 8, filesState.grid.spans);
    var missLine = document.createElement('div');
    if (miss.total === 0) {
      missLine.className = 'muted';
      missLine.textContent = '未缓存区间：无（' +
        (minBytes > 0 ? '≥' + p.pgBytes(minBytes) + ' 的空洞为空' : '全部已缓存') + '）';
    } else {
      var holes = 0;
      cells.forEach(function (c) { if (num(c.filled) < num(c.length)) { holes += 1; } });
      missLine.style.color = 'var(--warn, #9e5a00)';
      missLine.textContent = '未缓存区间（≥' + p.pgBytes(minBytes) + '，共 ' + miss.total + ' 段，' +
        holes + '/' + cells.length + ' 格有缺口）：' +
        miss.spans.map(p.pgSpanText).join('，') + (miss.truncated ? '，…' : '');
    }
    box.appendChild(missLine);
  }

  // ---- 池管理 / 条目浏览器 DOM 装配（管理员操作；失败只改 banner，不清空已渲染数据）----

  var entriesState = { pool: '', volume: '', state: '', prefix: '', sort: '', offset: 0, limit: 50, total: 0 };
  var detailState = { volume: '', path: '', size: 0, offset: 0, length: 4096 };

  function entriesBanner(text, kind) {
    var box = el('v2-cp-d-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function createBanner(text, kind) {
    var box = el('v2-cp-create-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  /** 打开条目浏览器（默认过滤为空）。 */
  function openEntries(poolName) {
    entriesState.pool = String(poolName || '');
    entriesState.offset = 0;
    var box = el('v2-cp-entries-box');
    if (box) { box.hidden = false; }
    var label = el('v2-cp-entries-pool');
    if (label) { label.textContent = entriesState.pool; }
    var d = el('v2-cp-entry-detail');
    if (d) { d.hidden = true; }
    loadEntries();
  }

  /** 读取当前过滤条件下的条目页。 */
  function loadEntries() {
    var a = api();
    if (!a || !entriesState.pool) { return Promise.resolve(); }
    entriesState.volume = valueOf('v2-cp-e-volume');
    entriesState.state = valueOf('v2-cp-e-state');
    entriesState.prefix = valueOf('v2-cp-e-prefix');
    entriesState.sort = valueOf('v2-cp-e-sort');
    entriesBanner('');
    var q = buildEntriesQuery(entriesState, entriesState.offset, entriesState.limit);
    return a.json('GET', '/api/cache/pools/' + encodeURIComponent(entriesState.pool) + '/entries?' + q)
      .then(function (body) { renderEntries(body || {}); })
      .catch(function (e) { entriesBanner('条目读取失败：' + (e && e.message ? e.message : e), 'warn'); });
  }

  function valueOf(id) {
    var node = el(id);
    return node ? String(node.value || '').trim() : '';
  }

  function renderEntries(body) {
    var tbody = el('v2-cp-e-body');
    if (!tbody) { return; }
    var entries = Array.isArray(body.entries) ? body.entries : [];
    entriesState.total = num(body.total);
    entriesState.offset = num(body.offset);
    entriesState.limit = num(body.limit) || entriesState.limit;
    tbody.textContent = '';
    entries.forEach(function (e) {
      var tr = document.createElement('tr');
      var vol = document.createElement('td'); vol.className = 'mono'; vol.textContent = e.volume || '—';
      tr.appendChild(vol);
      // 长路径**中间省略**（保留头尾：头=卷/容器，尾=blob 名，两端口都有排查价值）；
      // 完整值经 title + 点击复制提供 —— 省略只是显示手段，绝不等于看不到。
      var p3 = pg();
      var path = document.createElement('td'); path.className = 'mono entry-path clip';
      var fullPath = String(e.path || '');
      path.textContent = p3 && p3.pgClipText ? p3.pgClipText(fullPath, 56) : fullPath;
      path.title = fullPath + '\n' + T('点击复制完整路径');
      path.style.cursor = 'copy';
      function copyPath(ev) {
        // 点行内其它控件（徽标/按钮）时不触发复制。
        if (ev && ev.target && ev.target !== path && ev.target.parentNode !== path) { return; }
        copyText(fullPath);
      }
      path.addEventListener('click', copyPath);
      makeActivatable(path, copyPath);
      if (e.window_part) {
        // **必须显示窗口区间**：同一密文 blob 有多个 4 MiB 窗口条目，只标「窗口」时
        // 几条在列表里完全一样，无法判断是重复还是错位（2026-12-02 生产实测）。
        var badge = document.createElement('span');
        badge.className = 'muted'; badge.style.fontSize = '10.5px';
        var p2 = pg();
        badge.textContent = ' · ' + (p2 && p2.pgWindowRangeText ? p2.pgWindowRangeText(e) : '窗口');
        path.appendChild(badge);
      }
      tr.appendChild(path);
      var size = document.createElement('td'); size.className = 'r num'; size.textContent = formatCacheBytes(num(e.size));
      tr.appendChild(size);
      var state = document.createElement('td'); state.textContent = formatEntryState(e.state);
      tr.appendChild(state);
      var at = document.createElement('td'); at.className = 'muted';
      at.textContent = e.access_at ? new Date(num(e.access_at) * 1000).toLocaleString() : '—';
      tr.appendChild(at);
      var ops = document.createElement('td');
      var view = document.createElement('button');
      view.className = 'btn'; view.type = 'button'; view.textContent = '查看片段';
      view.addEventListener('click', function () { openEntry(e); });
      ops.appendChild(view);
      var del = document.createElement('button');
      del.className = 'btn btn-danger'; del.type = 'button'; del.textContent = '删除';
      del.style.marginLeft = '6px';
      del.addEventListener('click', function () { deleteEntry(e); });
      ops.appendChild(del);
      tr.appendChild(ops);
      tbody.appendChild(tr);
    });
    var page = el('v2-cp-e-page');
    if (page) {
      var from = entriesState.total === 0 ? 0 : entriesState.offset + 1;
      var to = entriesState.offset + entries.length;
      page.textContent = '共 ' + entriesState.total + ' 条 · 当前 ' + from + '–' + to;
    }
    applyListRefocus();
  }

  /** 打开单条目的内容片段查看器。 */
  function openEntry(entry) {
    detailState.volume = String(entry.volume || '');
    detailState.path = String(entry.path || '');
    detailState.size = num(entry.size);
    detailState.offset = 0;
    detailState.length = clampEntryRange(0, 4096, detailState.size).length;
    var box = el('v2-cp-entry-detail');
    if (box) { box.hidden = false; }
    setValue('v2-cp-d-offset', detailState.offset);
    setValue('v2-cp-d-length', detailState.length);
    var p = el('v2-cp-d-path');
    if (p) { p.textContent = detailState.volume + ':' + detailState.path; }
    var meta = el('v2-cp-d-meta');
    if (meta) {
      meta.textContent = 'size=' + formatCacheBytes(detailState.size) + '（' + detailState.size + ' B）· ' +
        formatEntryState(entry.state) + (entry.local_hash ? ' · sha256=' + String(entry.local_hash).slice(0, 12) + '…' : '');
    }
    loadEntryContent();
  }

  function setValue(id, v) {
    var node = el(id);
    if (node) { node.value = String(v); }
  }

  /** 读取并渲染当前 detailState 的片段。 */
  function loadEntryContent() {
    var a = api();
    if (!a || !detailState.path) { return Promise.resolve(); }
    var r = clampEntryRange(valueOf('v2-cp-d-offset'), valueOf('v2-cp-d-length'), detailState.size);
    detailState.offset = r.offset;
    detailState.length = r.length;
    entriesBanner('');
    var q = buildContentQuery(detailState.volume, detailState.path, r.offset, r.length);
    return a.json('GET', '/api/cache/pools/' + encodeURIComponent(entriesState.pool) + '/entry?' + q)
      .then(function (body) {
        var dump = el('v2-cp-d-dump');
        if (!dump) { return; }
        var lines = formatHexDump(body.hex, body.ascii, num(body.offset));
        if (lines.length === 0) {
          dump.textContent = '（该偏移处没有数据：offset=' + num(body.offset) + ' ≥ size=' + num(body.size) + '）';
        } else {
          dump.textContent = lines.join('\n');
        }
        var meta = el('v2-cp-d-meta');
        if (meta) {
          meta.textContent = 'offset=' + num(body.offset) + ' · 读取 ' + num(body.length) + ' B · size=' +
            formatCacheBytes(num(body.size));
        }
      })
      .catch(function (e) { entriesBanner('片段读取失败：' + (e && e.message ? e.message : e), 'warn'); });
  }

  /**
   * confirmUI 统一确认入口。
   *
   * v2 页面对破坏性动作有**唯一实现** `v2confirm`（danger 样式 + 焦点陷阱 + 异步 onOk）；
   * 本文件是 v1 根级脚本、也被 v2 的「缓存池」分区加载 ⇒ 优先 v2confirm，缺失时回落原生 confirm
   * （v1 旧页面不保证有 v2 模块）。**不要**直接写 `window.confirm(...)`（门禁 cache_confirm_gate 守）。
   *
   * **`run` 是真正的动作**（可选）：交回 `v2confirm` 作为回调 ⇒ 请求期间对话框保持打开、
   * Ok 变「处理中…」并禁止重复提交，失败原因也显示在框内。若把动作放在 `.then` 里，
   * 框会先关，清空一个池（逐条删文件）期间用户毫无反馈、还能再点一次。
   *
   * @param {{title:string, message:string, okText?:string, danger?:boolean}} opts
   * @param {function():Promise|undefined} [run] 确认后要执行的动作
   * @returns {Promise<*>} run 的结果（未提供 run 时返回 true/false 表示是否确认）
   */
  function confirmUI(opts, run) {
    var work = typeof run === 'function' ? run : null;
    if (window.v2confirm) {
      return Promise.resolve(window.v2confirm({
        title: opts.title, message: opts.message, okText: opts.okText || '确定', danger: opts.danger !== false
      }, work || undefined));
    }
    // v1 回落：原生 confirm 没有"busy 态"可言，确认后直接执行。
    if (!window.confirm(opts.message)) { return Promise.resolve(false); }
    return Promise.resolve(work ? work() : true);
  }

  /** markListRefocus 登记「重渲染后焦点回列表」（v2dom 缺失时静默跳过）。 */
  function markListRefocus(selector) {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.markRefocus) { d.markRefocus(selector); }
  }

  /** applyListRefocus 视图 render 末尾调用（v2dom 缺失时静默跳过）。 */
  function applyListRefocus() {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.applyRefocus) { d.applyRefocus(); }
  }

  /** 删除单条目（awaiting_upload 时提示可 force）。 */
  function deleteEntry(entry) {
    var a = api();
    if (!a) { return Promise.resolve(); }
    var label = entry.volume + ':' + entry.path;
    var q = 'volume=' + encodeURIComponent(entry.volume) + '&path=' + encodeURIComponent(entry.path);
    var base = '/api/cache/pools/' + encodeURIComponent(entriesState.pool) + '/entry?' + q;
    // 动作作为 run 交回 v2confirm ⇒ 请求期间对话框保持打开、Ok 变「处理中…」（防重复点击）。
    return confirmUI({
      title: '删除缓存条目？',
      message: '将删除本地缓存副本 ' + label + '。远端数据不受影响；awaiting_upload（唯一副本）会被拒绝。',
      okText: '删除', danger: true
    }, function () {
      return a.json('DELETE', base)
        .then(function () { markListRefocus('#v2-cp-e-body'); entriesBanner('已删除条目', ''); return loadEntries(); })
        .catch(function (e) {
          var msg = e && e.message ? e.message : String(e);
          if (String(msg).indexOf('唯一副本') < 0) {
            entriesBanner('删除失败：' + msg, 'warn');
            throw e;   // 抛回给 v2confirm：失败原因显示在框内（框保持打开，用户可改主意）
          }
          // 唯一副本：**额外**一次危险确认（独立标题 + 代价说明 + danger 样式）。
          return confirmUI({
            title: '这是唯一副本，确认丢弃？',
            message: msg + ' —— 丢弃后该内容无法从缓存恢复；远端若也已无此文件则彻底丢失。',
            okText: '强制丢弃', danger: true
          }, function () {
            return a.json('DELETE', base + '&force=true')
              .then(function () {
                markListRefocus('#v2-cp-e-body');
                entriesBanner('已强制删除条目（awaiting_upload）', '');
                return loadEntries();
              });
          });
        });
    });
  }

  /** 删除 UI 创建的池（YAML 池由服务端 403 拒绝）。 */
  function deletePool(pool) {
    var a = api();
    if (!a) { return Promise.resolve(); }
    if (!poolDeletable(pool)) {
      banner('该池由配置文件声明，只能修改 sproxy.yaml 后重启删除', 'warn');
      return Promise.resolve();
    }
    // 删除池可能**逐条清空**大量缓存文件（秒级到分钟级）⇒ 动作交回 v2confirm，
    // 期间框保持打开 + Ok「处理中…」，用户能看到"正在进行"而不是以为没生效。
    return confirmUI({
      title: '删除缓存池？',
      message: '将删除池「' + pool.name + '」的本地缓存文件并移除声明（远端数据不受影响）；' +
        '池内 awaiting_upload 条目会导致拒绝，需先确认远端内容或强制删除。',
      okText: '删除', danger: true
    }, function () {
      return a.json('DELETE', '/api/cache/pools/' + encodeURIComponent(pool.name))
        .then(function () {
          markListRefocus('#v2-cp-body');
          banner('已删除缓存池 ' + pool.name, '');
          return load();
        });
    });
  }

  /** 提交「新建缓存池」表单。 */
  function submitCreatePool() {
    var a = api();
    if (!a) { return Promise.resolve(); }
    var built = buildPoolCreatePayload({
      name: valueOf('v2-cp-f-name'),
      path: valueOf('v2-cp-f-path'),
      maxMiB: valueOf('v2-cp-f-max'),
      defaultAction: valueOf('v2-cp-f-action'),
      match: valueOf('v2-cp-f-match'),
    });
    if (!built.ok) { createBanner(built.error, 'warn'); return Promise.resolve(); }
    createBanner('创建中…', '');
    return a.json('POST', '/api/cache/pools', {
      body: new TextEncoder().encode(JSON.stringify(built.payload)),
      contentType: 'application/json',
    })
      .then(function (body) {
        // 明确「已持久化 + 重启自动恢复」：用户实测反馈过「接口创建的重启后好像没了」，
        // 提示必须回答这个疑问（覆盖文件 = meta/cache-pools.ui.yaml）。
        createBanner('已创建缓存池 ' + (body && body.name ? body.name : built.payload.name) +
          '（立即生效；已持久化到 meta/cache-pools.ui.yaml，重启后自动恢复）', '');
        var box = el('v2-cp-create-box');
        if (box) { box.hidden = true; }
        return load();
      })
      .catch(function (e) { createBanner('创建失败：' + (e && e.message ? e.message : e), 'warn'); });
  }

  /** 绑定池管理/条目浏览器的一次性事件（幂等：init 只调一次）。 */
  function bindAdminControls() {
    on('v2-cp-new', 'click', function () {
      var box = el('v2-cp-create-box');
      if (box) { box.hidden = !box.hidden; }
      createBanner('');
    });
    on('v2-cp-create-cancel', 'click', function () {
      var box = el('v2-cp-create-box');
      if (box) { box.hidden = true; }
      createBanner('');
    });
    on('v2-cp-create-submit', 'click', submitCreatePool);
    on('v2-cp-files-close', 'click', function () {
      var box = el('v2-cp-files-box');
      if (box) { box.hidden = true; }
      filesState.pool = '';
    });
    // 排序/前缀/卷变化都回到第一页（否则会停在旧偏移上，看起来"结果变少了"）。
    on('v2-cp-f-refresh', 'click', function () { filesState.offset = 0; loadFiles(); });
    on('v2-cp-f-sort', 'change', function () { filesState.offset = 0; loadFiles(); });
    on('v2-cp-f-prev', 'click', function () {
      filesState.offset = Math.max(0, filesState.offset - filesPageLimit);
      loadFiles();
    });
    on('v2-cp-f-next', 'click', function () {
      if (filesState.offset + filesPageLimit >= filesState.total) { return; }
      filesState.offset += filesPageLimit;
      loadFiles();
    });
    on('v2-cp-grid-missing-only', 'change', renderGridRanges);
    on('v2-cp-grid-missing-min', 'change', renderGridRanges);
    on('v2-cp-grid-close', 'click', function () {
      var box = el('v2-cp-grid-box');
      if (box) { box.hidden = true; }
    });
    on('v2-cp-entries-close', 'click', function () {
      var box = el('v2-cp-entries-box');
      if (box) { box.hidden = true; }
      entriesState.pool = '';
    });
    on('v2-cp-e-refresh', 'click', function () { entriesState.offset = 0; loadEntries(); });
    on('v2-cp-e-sort', 'change', function () { entriesState.offset = 0; loadEntries(); });
    on('v2-cp-e-prev', 'click', function () {
      entriesState.offset = Math.max(0, entriesState.offset - entriesState.limit);
      loadEntries();
    });
    on('v2-cp-e-next', 'click', function () {
      if (entriesState.offset + entriesState.limit >= entriesState.total) { return; }
      entriesState.offset += entriesState.limit;
      loadEntries();
    });
    on('v2-cp-d-load', 'click', loadEntryContent);
    on('v2-cp-d-prev', 'click', function () {
      setValue('v2-cp-d-offset', stepEntryOffset(detailState.offset, detailState.length, detailState.size, -1));
      loadEntryContent();
    });
    on('v2-cp-d-next', 'click', function () {
      setValue('v2-cp-d-offset', stepEntryOffset(detailState.offset, detailState.length, detailState.size, 1));
      loadEntryContent();
    });
    on('v2-cp-d-close', 'click', function () {
      var box = el('v2-cp-entry-detail');
      if (box) { box.hidden = true; }
    });
    on('v2-cp-d-delete', 'click', function () {
      deleteEntry({ volume: detailState.volume, path: detailState.path });
    });
  }

  function on(id, evt, fn) {
    var node = el(id);
    if (node) { node.addEventListener(evt, fn); }
  }

  // ---- 按原始文件聚合 + 分块进度网格（设计 2026-12-01；数据源 /files 与 /file）----

  var filesState = { pool: '', volume: '', prefix: '', sort: '', offset: 0, total: 0, grid: null, selected: -1 };
  var filesPageLimit = 200;

  function filesBanner(text, kind) {
    var box = el('v2-cp-files-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function gridBanner(text, kind) {
    var box = el('v2-cp-grid-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function pg() {
    return typeof window === 'undefined' ? null : window.progressGrid;
  }

  /** 打开「按原始文件」视图（默认空过滤）。 */
  function openFiles(poolName) {
    filesState.pool = String(poolName || '');
    filesState.volume = '';
    filesState.prefix = '';
    filesState.offset = 0;
    filesState.total = 0;
    var box = el('v2-cp-files-box');
    if (box) { box.hidden = false; }
    var label = el('v2-cp-files-pool');
    if (label) { label.textContent = filesState.pool; }
    var gbox = el('v2-cp-grid-box');
    if (gbox) { gbox.hidden = true; }
    loadFiles();
  }

  /** 文件视图加载占位：聚合端点要扫全量条目（实测 2000+ 文件约 8s），
   *  无反馈会让用户以为「打开后空白 = 坏了」。 */
  function filesLoading(text) {
    var tbody = el('v2-cp-files-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    var tr = document.createElement('tr');
    var td = document.createElement('td');
    td.colSpan = 6; td.className = 'muted'; td.textContent = text;
    tr.appendChild(td); tbody.appendChild(tr);
  }

  /** 读取文件列表（聚合视图）。 */
  function loadFiles() {
    var a = api();
    if (!a || !filesState.pool) { return Promise.resolve(); }
    filesLoading('加载中…（全量聚合，文件多时需数秒）');
    filesState.volume = valueOf('v2-cp-f-volume');
    filesState.prefix = valueOf('v2-cp-f-prefix');
    filesState.sort = valueOf('v2-cp-f-sort');
    filesBanner('');
    var q = 'volume=' + encodeURIComponent(filesState.volume) + '&prefix=' + encodeURIComponent(filesState.prefix) +
      '&limit=' + filesPageLimit + '&offset=' + num(filesState.offset);
    if (filesState.sort) { q += '&sort=' + encodeURIComponent(filesState.sort); }
    return a.json('GET', '/api/cache/pools/' + encodeURIComponent(filesState.pool) + '/files?' + q)
      .then(function (body) { renderFiles(body || {}); })
      .catch(function (e) {
        filesLoading('（读取失败，详见上方提示）');
        filesBanner('原始文件列表读取失败：' + (e && e.message ? e.message : e), 'warn');
      });
  }

  function renderFiles(body) {
    var tbody = el('v2-cp-files-body');
    if (!tbody) { return; }
    var files = Array.isArray(body.files) ? body.files : [];
    tbody.textContent = '';
    var p = pg();
    files.forEach(function (f) {
      var tr = document.createElement('tr');
      tr.className = 'file';
      var vol = document.createElement('td'); vol.className = 'mono'; vol.textContent = f.volume || '—';
      tr.appendChild(vol);
      var pathCell = document.createElement('td');
      pathCell.className = 'clip';
      var pathLine = document.createElement('div');
      pathLine.className = 'mono';
      pathLine.style.overflow = 'hidden';
      pathLine.style.textOverflow = 'ellipsis';
      pathLine.style.whiteSpace = 'nowrap';
      var fullLabel = String(f.logical_volume || f.volume || '') + ':' + String(f.path || '');
      pathLine.title = fullLabel + '\n' + T('点击复制完整路径');
      pathCell.style.cursor = 'copy';
      function onPathActivate(ev) {
        if (ev && ev.target !== pathCell && ev.target !== pathLine) { return; }
        copyText(fullLabel);
        openFileGrid(f);
      }
      pathCell.addEventListener('click', onPathActivate);
      makeActivatable(pathCell, onPathActivate);
      pathLine.textContent = (f.logical_volume && f.logical_volume !== f.volume ? f.logical_volume + ':' : '') +
        String(f.path || '');
      pathCell.appendChild(pathLine);
      tr.appendChild(pathCell);
      var size = document.createElement('td'); size.className = 'r num';
      // **下界标注**：size_lower_bound ⇒ 文件真实长度未知（无解析器卷上只有满窗窗口条目），
      // 大小与覆盖率都只是下界，必须显示 `≥`，否则会被误读成精确值。
      var lower = !!f.size_lower_bound;
      var sizeText = p ? p.pgBytes(f.size) : String(f.size);
      size.textContent = (lower ? '≥' : '') + sizeText;
      if (lower) { size.title = '文件真实长度未知（只有满窗窗口条目）；大小与覆盖率均为下界'; }
      tr.appendChild(size);
      var cov = document.createElement('td');
      var bar = document.createElement('div'); bar.className = 'cov';
      var fill = document.createElement('i');
      fill.style.width = Math.min(100, Math.max(0, num(f.coverage_bp) / 100)) + '%';
      bar.appendChild(fill);
      var txt = document.createElement('div'); txt.className = 'muted'; txt.style.fontSize = '10.5px';
      txt.textContent = (lower ? '≥' : '') + (p ? p.pgCoverage(f.coverage_bp) : '') +
        ' · ' + (p ? p.pgBytes(f.cached_bytes) : '');
      cov.appendChild(bar); cov.appendChild(txt); tr.appendChild(cov);
      var n = document.createElement('td'); n.className = 'r num'; n.textContent = String(f.entries || 0);
      tr.appendChild(n);
      var u = document.createElement('td'); u.className = 'r num';
      u.textContent = String(f.unresolved || 0);
      if (num(f.unresolved) > 0) {
        u.style.color = '#d29922';
        // 原因分布：只给数字时运维无法判断是「文件已删（可清）」还是「meta 读不到（查卷）」。
        // 27 字符空间有限 ⇒ 主格只放数字，原因作为 title + 小字（可读不占列宽）。
        var reasons = formatUnresolvedReasons(f.unresolved_reasons);
        if (reasons) {
          u.title = reasons;
          var hint = document.createElement('div');
          hint.className = 'muted';
          hint.style.fontSize = '10px';
          hint.textContent = reasons;
          u.appendChild(hint);
        }
      }
      tr.appendChild(u);
      // 行可点击（打开该文件的网格）：必须**键盘可达** —— 只绑 click 会让键盘用户完全打不开
      // （本仓 v2 有 keyboard.js 处理列表导航，说明键盘可达是一等要求）。
      tr.tabIndex = 0;
      tr.setAttribute('role', 'button');
      tr.title = String(f.logical_volume || f.volume || '') + ':' + String(f.path || '') +
        '（回车打开网格）';
      var openRow = function () { openFileGrid(f); };
      tr.addEventListener('click', openRow);
      tr.addEventListener('keydown', function (ev) {
        if (ev.key === 'Enter' || ev.key === ' ') {
          ev.preventDefault(); // 空格默认会滚动页面
          openRow();
        }
      });
      tbody.appendChild(tr);
    });
    if (files.length === 0) {
      var empty = document.createElement('tr');
      var td = document.createElement('td');
      td.colSpan = 6; td.className = 'muted'; td.textContent = '（没有匹配的缓存条目）';
      empty.appendChild(td); tbody.appendChild(empty);
    }
    // 分页信息：**必须显示总数**——否则「只看到 200 行」会被误认为「池里只有 200 个文件」。
    filesState.total = num(body.total) || 0;
    var page = el('v2-cp-f-page');
    if (page) {
      var from = filesState.total === 0 ? 0 : num(body.offset) + 1;
      var to = num(body.offset) + files.length;
      // 用带模板的词条（数字归一成 #）⇒ 英文模式也能翻译。
      page.textContent = T('共 # 个文件 · 当前 #–#').replace('#', filesState.total)
        .replace('#', from).replace('#', to);
    }
    var prev = el('v2-cp-f-prev'), next = el('v2-cp-f-next');
    if (prev) { prev.disabled = num(body.offset) <= 0; }
    if (next) { next.disabled = num(body.offset) + files.length >= filesState.total; }
  }

  /** 打开单文件网格。 */
  function openFileGrid(f) {
    var a = api();
    if (!a) { return Promise.resolve(); }
    filesState.grid = null; filesState.selected = -1;
    var box = el('v2-cp-grid-box');
    if (box) { box.hidden = false; }
    var title = el('v2-cp-grid-title');
    if (title) { title.textContent = String(f.logical_volume || f.volume) + ':' + String(f.path || ''); }
    var detail = el('v2-cp-grid-detail');
    if (detail) { detail.hidden = true; }
    var q = 'volume=' + encodeURIComponent(f.volume) + '&path=' + encodeURIComponent(f.path) +
      '&logical_volume=' + encodeURIComponent(f.logical_volume || '');
    gridBanner('加载中…（重扫条目，文件多时需数秒）');
    return a.json('GET', '/api/cache/pools/' + encodeURIComponent(filesState.pool) + '/file?' + q)
      .then(function (body) { renderGrid(body || {}); })
      .catch(function (e) { gridBanner('网格读取失败：' + (e && e.message ? e.message : e), 'warn'); });
  }

  function renderGrid(body) {
    var p = pg();
    var host = el('v2-cp-grid');
    if (!p || !host) { return; }
    filesState.grid = body.grid || { cells: [] };
    gridBanner('');
    var summary = el('v2-cp-grid-summary');
    if (summary) {
      summary.textContent = 'size ' + p.pgBytes(body.size) + ' · 覆盖率 ' + p.pgCoverage(filesState.grid.coverage_bp) +
        ' · ' + filesState.grid.cells.length + ' 格（' + p.pgBytes(filesState.grid.basis) + '/格）' +
        (filesState.grid.truncated ? ' · 已自动放大粒度' : '');
    }
    var legend = el('v2-cp-grid-legend');
    if (legend) {
      legend.textContent = '';
      p.pgLegend().forEach(function (it) {
        var sp = document.createElement('span');
        var sw = document.createElement('i'); sw.className = 'pg-sw ' + it.cls;
        sp.appendChild(sw);
        sp.appendChild(document.createTextNode(it.label));
        legend.appendChild(sp);
      });
    }
    p.pgRender(host, filesState.grid, { cols: 32, onSelect: selectGridCell });
    renderGridRanges();

    var ubox = el('v2-cp-grid-unresolved');
    var ul = el('v2-cp-grid-unresolved-list');
    var unresolved = Array.isArray(body.unresolved) ? body.unresolved : [];
    if (ubox && ul) {
      ubox.hidden = unresolved.length === 0;
      ul.textContent = '';
      unresolved.forEach(function (u) {
        var li = document.createElement('li');
        li.textContent = String(u.physical || '') + ' — ' + String(u.reason || '');
        ul.appendChild(li);
      });
    }
  }

  /** 选中网格单元：展示逻辑区间 + 物理落点明细。 */
  function selectGridCell(index, cell) {
    filesState.selected = index;
    var box = el('v2-cp-grid-detail');
    if (!box) { return; }
    box.hidden = false;
    var p = pg();
    var lines = [];
    lines.push('第 ' + (num(cell.index) + 1) + ' 块 · 逻辑 ' + p.pgBytes(cell.offset) + ' – ' +
      p.pgBytes(num(cell.offset) + num(cell.length)) + '（' + num(cell.length) + ' B）');
    lines.push('状态：' + p.pgStateLabel(cell.state) + ' · 已缓存 ' + p.pgBytes(cell.filled) + '（' +
      (num(cell.length) ? Math.round(num(cell.filled) * 100 / num(cell.length)) : 0) + '%）');
    var refs = Array.isArray(cell.refs) ? cell.refs : [];
    if (refs.length === 0) {
      lines.push('物理落点：无（该格未命中缓存）');
    } else {
      lines.push('物理落点：');
      refs.forEach(function (r) {
        lines.push('  ' + String(r.volume || '') + ':' + String(r.path || '') + ' @ ' +
          p.pgBytes(r.offset) + ' – ' + p.pgBytes(num(r.offset) + num(r.length)) +
          ' · ' + String(r.kind || '') + ' · ' + String(r.state || ''));
      });
    }
    box.textContent = lines.join('\n');
    box.style.whiteSpace = 'pre-wrap';
  }

  var inited = false;
  function init() {
    if (inited) { return load(); }
    inited = true;
    var r = el('v2-cp-refresh');
    if (r) { r.addEventListener('click', function () { load(); }); }
    bindAdminControls();
    return load();
  }

  // 唯一发布点：浏览器/Node 都用全局 `cachePools`（其他脚本只读它，不做 module 解析胶水）。
  if (typeof globalThis !== 'undefined') { globalThis.cachePools = API; }
  // CJS 静态命名导出：`node --test` 里可 `import { formatCacheUsage } from './cache-pools.js'`。
  // 注意：web/static 根下的经典脚本必须走 `module.exports`，不能用 ESM `export` —— 浏览器以
  // `<script>`（非 type=module）加载，且其他脚本按全局标识符引用它。`node --test` 的 ESM 入口
  // 能对 CJS 模块做命名导出静态识别（`module.exports.x = ...` 字面形式）。
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = API;
    module.exports.formatCacheBytes = formatCacheBytes;
    module.exports.formatCacheUsage = formatCacheUsage;
    module.exports.formatCacheHitRate = formatCacheHitRate;
    module.exports.formatPoolOps = formatPoolOps;
    module.exports.formatPoolVolumes = formatPoolVolumes;
    module.exports.formatUnresolvedReasons = formatUnresolvedReasons;
    module.exports.applyCanManage = applyCanManage;
    module.exports.renderDisabledPools = renderDisabledPools;
    module.exports.normalizePoolConfig = normalizePoolConfig;
    module.exports.formatPoolPersisted = formatPoolPersisted;
    module.exports.formatPoolConfigLine = formatPoolConfigLine;
    module.exports.fmtNanos = fmtNanos;
    module.exports.normalizePools = normalizePools;
    module.exports.poolUsagePct = poolUsagePct;
    module.exports.formatStorageText = formatStorageText;
    module.exports.parseRemoteCacheCounters = parseRemoteCacheCounters;
    module.exports.formatRemoteCacheHitLine = formatRemoteCacheHitLine;
    module.exports.localOnlyReasonText = localOnlyReasonText;
    module.exports.formatCacheVolumeStats = formatCacheVolumeStats;
    module.exports.cacheSourceLabel = cacheSourceLabel;
    module.exports.cacheBaselineText = cacheBaselineText;
    module.exports.cacheExtraText = cacheExtraText;
    module.exports.cachePurgeConfirmMessage = cachePurgeConfirmMessage;
    module.exports.formatEntryState = formatEntryState;
    module.exports.buildEntriesQuery = buildEntriesQuery;
    module.exports.buildContentQuery = buildContentQuery;
    module.exports.clampEntryRange = clampEntryRange;
    module.exports.stepEntryOffset = stepEntryOffset;
    module.exports.formatHexDump = formatHexDump;
    module.exports.poolDeletable = poolDeletable;
    module.exports.buildPoolCreatePayload = buildPoolCreatePayload;
    module.exports.cachePurgeForceConfirmMessage = cachePurgeForceConfirmMessage;
    module.exports.poolUsageSnippet = poolUsageSnippet;
  }
})();
