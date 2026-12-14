// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 控制台：概览、云端任务、待处理事项、审计、配置、通知、巡检、接入。
'use strict';

(function () {
  if (typeof document === 'undefined') { return; }

  // 错误文案/技术原文：**唯一实现**在 v2/error-text.js（window.v2err）。
  // 此处只做别名，禁止再复制一份实现（历史上曾 16 份重复，改判据需改 16 处）。
  var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
    return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
  };
  var errTech = (typeof window !== 'undefined' && window.v2err) ? window.v2err.tech : function (e) { return (e && e.message) || ''; };
  /** 写操作在途保护（唯一实现 v2/inflight.js）；未加载时退化为直接调用。 */

  /** 「最新请求胜出」令牌（唯一实现见 v2/latest.js；未装配时退化为不丢弃）。 */
  function latestToken(channel) {
    return (typeof window !== 'undefined' && window.v2latest)
      ? window.v2latest.track(channel)
      : { stale: function () { return false; } };
  }

  // inflightGuard：唯一实现 `v2/inflight.js`；缺库容错统一在 `v2/dom.js`（本文件不再各写一份）。
  var inflightGuard = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.inflightGuard
    : (typeof require === 'function' ? require('./dom.js').inflightGuard : function (btn, fn) { return fn(); });

  var api = window.v2api, fmt = window.sharedFormat;
  // ops：批量结果汇总的唯一实现（`files-ops.batchFailSummary`，与文件批量重命名共用）。
  var tpText = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.tp
    : function (tpl) { return String(tpl == null ? '' : tpl); };
  var ops = (typeof window !== 'undefined') ? window.v2ops : null;
  if (!api || !fmt) { return; }
  /**
   * 错误文案唯一入口（`v2/error-text.js`）：用户语言 + 技术原文，避免各视图自行拼
   * `'XX失败：' + e.message`（那会把服务端面向开发者的英文原文直接显示给用户）。
   * 未加载时降级为原文拼接（不静默吞错）。
   */



  /** DOM 小工具：唯一实现在 v2/dom.js（`el` 在 22 个视图里各写过一份）。 */
  var el = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.el : function (id) { return document.getElementById(id); };
  /**
   * 两域分区表（**唯一来源** = 左栏 DOM，这里只声明「域 → 默认分区」与校验集合）。
   *
   * 2026-12-07 信息架构重构：顶层拆成「控制台（运营）」与「系统（基础设施）」，
   * 控制台只保留 概览 / 云端任务（迁移中）/ 分享链接 / 待处理事项；
   * 卷 / 缓存池 / Mesh / Hub / 巡检 / 审计 / 接入 / 配置 / 通知 归入「系统」。
   */
  var DOMAIN_SECTIONS = {
    console: ['overview', 'shares', 'issues'],
    system: ['volumes', 'cache', 'mesh', 'hub', 'verify', 'audit', 'access', 'config', 'notify']
  };
  var DOMAIN_DEFAULT = { console: 'overview', system: 'volumes' };

  function domainOf(section) {
    // 任务表归「传输」页（2026-12-09 片 4）：唯一引擎在这里，页面宿主在 transfer。
    if (section === 'tasks') { return 'transfer'; }
    if (DOMAIN_SECTIONS.system.indexOf(section) >= 0) { return 'system'; }
    if (DOMAIN_SECTIONS.console.indexOf(section) >= 0) { return 'console'; }
    return '';
  }

  /** parseParams 解析 `?k=v&k2=v2`（坏参数忽略）。 */
  function parseParams(qs) {
    var params = {};
    (qs || '').split('&').forEach(function (kv) {
      if (!kv) { return; }
      var i = kv.indexOf('=');
      var k = i < 0 ? kv : kv.slice(0, i);
      var v = i < 0 ? '' : kv.slice(i + 1);
      try { params[decodeURIComponent(k)] = decodeURIComponent(v); } catch (e) { /* 忽略坏参数 */ }
    });
    return params;
  }

  function isActive() {
    var h = window.location.hash || '';
    return h.indexOf('#/console') === 0 || h.indexOf('#/system') === 0 || h.indexOf('#/transfer') === 0;
  }

  /** 解析 #/<domain>[/<section>]?k=v（未知 section 回落到该域默认项）。 */
  function parseConsoleHash() {
    var raw = String(window.location.hash || '').replace(/^#\/?/, '');
    var parts = raw.split('?');
    var seg = parts[0].split('/');
    var domain = seg[0];
    if (domain === 'transfer') {
      // 传输页承载任务表：`#/transfer` = 任务视图（含 q/status/vol/size/sort/order/page 参数）。
      return { domain: 'transfer', section: 'tasks', params: parseParams(parts[1]) };
    }
    if (!DOMAIN_SECTIONS[domain]) { return null; }
    var section = seg[1] || DOMAIN_DEFAULT[domain];
    if (DOMAIN_SECTIONS[domain].indexOf(section) < 0) {
      // 分区属于**另一个域**时（如 `#/console/cache`、`#/console/config`）必须跨域纠正，
      // 不能静默回落本域默认值：此前 URL 停在 `#/console/cache` 而界面渲染的是控制台**概览**
      // ⇒ 刷新/收藏/分享都指向与所见不一致的地址（2026-12-12 实测）。
      var owner = domainOf(section);
      if (owner && owner !== domain) {
        return { domain: domain, section: section, params: parseParams(parts[1]), redirect: owner + '/' + section };
      }
      section = DOMAIN_DEFAULT[domain];
    }
    var params = {};
    (parts[1] || '').split('&').forEach(function (kv) {
      if (!kv) { return; }
      var i = kv.indexOf('=');
      var k = i < 0 ? kv : kv.slice(0, i);
      var v = i < 0 ? '' : kv.slice(i + 1);
      try { params[decodeURIComponent(k)] = decodeURIComponent(v); } catch (e) { /* 忽略坏参数 */ }
    });
    return { domain: domain, section: section, params: params };
  }

  /** queryOf 把参数对象还原成 `?k=v`（跨域纠正时保留筛选条件）。 */
  function queryOf(params) {
    var keys = Object.keys(params || {});
    if (!keys.length) { return ''; }
    return '?' + keys.map(function (k) {
      return encodeURIComponent(k) + '=' + encodeURIComponent(params[k]);
    }).join('&');
  }

  /** paneHash 生成某分区对应的 hash（默认项省略段落，保持短链）。 */
  function paneHash(section) {
    var d = domainOf(section) || 'console';
    if (d === 'transfer') { return '#/transfer' + taskParams(); }
    var tail = (section === DOMAIN_DEFAULT[d]) ? '' : ('/' + section);
    var extra = '';
    if (section === 'tasks') { extra = taskParams(); }
    // 事项页的搜索/状态筛选同样进 URL（与传输页、审计页**同一口径**）：
    // 此前只有传输页带参数 ⇒ 刷新/后退/分享会丢掉事项页的筛选（2026-12-13 实测）。
    if (section === 'issues') { extra = issueParams(); }
    return '#/' + d + tail + extra;
  }

  function issueParams() {
    // `issues` 的 `var` 声明在文件后段：paneHash 可能在赋值前被调用 ⇒ 必须防 undefined。
    var st = issues || {};
    var q = [];
    if (st.q) { q.push('q=' + encodeURIComponent(st.q)); }
    if (st.status) { q.push('status=' + encodeURIComponent(st.status)); }
    return q.length ? '?' + q.join('&') : '';
  }

  function syncIssueHash() {
    if (pane !== 'issues') { return; }
    try { history.replaceState(null, '', paneHash('issues')); } catch (e) { /* file:// */ }
  }

  function applyIssueParams(params) {
    var p = params || {};
    issues.q = p.q || '';
    issues.status = p.status || '';
    issues.offset = 0;
    var iq = el('v2-cs-issues-q'); if (iq) { iq.value = issues.q; }
    var ist = el('v2-cs-issues-status'); if (ist) { ist.value = issues.status; }
  }

  function taskParams() {
    var q = [];
    if (tasks.q) { q.push('q=' + encodeURIComponent(tasks.q)); }
    if (tasks.status) { q.push('status=' + encodeURIComponent(tasks.status)); }
    if (tasks.vol) { q.push('vol=' + encodeURIComponent(tasks.vol)); }
    if (tasks.size) { q.push('size=' + encodeURIComponent(tasks.size)); }
    if (tasks.sort !== 'updated') { q.push('sort=' + encodeURIComponent(tasks.sort)); }
    if (tasks.order !== 'desc') { q.push('order=' + encodeURIComponent(tasks.order)); }
    if (tasks.page > 1) { q.push('page=' + tasks.page); }
    return q.length ? '?' + q.join('&') : '';
  }

  function syncTaskHash() {
    if (pane !== 'tasks') { return; }
    try { history.replaceState(null, '', paneHash('tasks')); } catch (e) { /* file:// */ }
  }

  /**
   * clearTaskFilters 清除传输页的搜索与全部筛选（空态里的「清除筛选」按钮用）。
   *
   * 三件事必须一起做：**状态**（tasks.*）、**控件显示值**、**URL**（筛选进 URL ⇒ 不清就与界面不一致）。
   */
  function clearTaskFilters() {
    tasks.q = ''; tasks.status = ''; tasks.vol = ''; tasks.size = ''; tasks.page = 1;
    var q = el('v2-cs-tasks-q'); if (q) { q.value = ''; }
    var st = el('v2-cs-tasks-status'); if (st) { st.value = ''; }
    var sz = el('v2-cs-tasks-size'); if (sz) { sz.value = ''; }
    var vo = el('v2-cs-tasks-vol'); if (vo) { vo.value = ''; }
    syncTaskHash();
    loadTasks();
  }

  function applyTaskParams(params) {
    var p = params || {};
    tasks.q = p.q || '';
    tasks.status = p.status || '';
    tasks.vol = p.vol || '';
    tasks.size = SIZE_RANGES[p.size] || p.size === 'unknown' ? p.size : '';
    tasks.sort = p.sort || 'updated';
    tasks.order = p.order === 'asc' ? 'asc' : 'desc';
    tasks.page = Math.max(1, Number(p.page) || 1);
    var q = el('v2-cs-tasks-q'); if (q) { q.value = tasks.q; }
    var st = el('v2-cs-tasks-status'); if (st) { st.value = tasks.status; }
    var sz = el('v2-cs-tasks-size'); if (sz) { sz.value = tasks.size; }
    // 注意：**不要**在这里再绑 change 监听 —— 真正的绑定在 init() 里。此前这里有一段复制粘贴，
    // 每应用一次 hash 参数就多挂一个监听器（重复触发 + 与 init 版本行为不一致）。
    var so = el('v2-cs-tasks-sort'); if (so) { so.value = tasks.sort; }
    var od = el('v2-cs-tasks-order'); if (od) { od.value = tasks.order; }
  }

  /**
   * 状态横幅：渲染实现统一在 v2/banner.js；本文件参数序为 (kind, text)。
   *
   * `boxId` 让**非概览分区**也能就地显示错误（此前所有分区的失败都写到概览的
   * `#v2-cs-state` ⇒ 用户切到「云端任务」/「待处理事项」时只看到空表格，看不到原因：
   * 实测 500 时这两页既不显示错误也不显示空态，纯一片空白）。
   */
  function banner(kind, text, tech, boxId) {
    // 第 4 参兼容 `boxId`（string，历史用法）与 `opts`（object，如 `{retry}`）——同在 volumes-console.js。
    var opts = (boxId && typeof boxId === 'object') ? boxId : {};
    var id = (typeof boxId === 'string' && boxId) ? boxId : (opts.boxId || 'v2-cs-state');
    // 只做参数归一，渲染统一交给 `v2/banner.js`（唯一实现；脚本顺序保证它在视图前加载）。
    // 不再保留本地 fallback：12 份逐字重复的 fallback 正是「新增视图又抄一份」的根源。
    window.v2banner.writeById(id, text, kind, tech, { retry: opts.retry });
  }

  /**
   * kpi 渲染一个 KPI 卡。
   *
   * @param {string} label 用户可见标题
   * @param {string} value 数值
   * @param {string} sub 用户可读的补充说明
   * @param {string} [tech] 技术口径（放 title，维护者仍可看到；不再占用户视线）
   * @param {string} [target] 可导航目标（KPI 从"只读数字"变成"可下钻入口"）
   */
  function kpi(label, value, sub, tech, target) {
    // 有 target 时渲染成 <button>：KPI 数字本身是最自然的"下钻入口"（文件数 → 文件页、
    // 失败数 → 失败任务）。无 target 时保持 <div>（不可点的卡片不该装成按钮）。
    var box = document.createElement(target ? 'button' : 'div');
    box.className = 'kpi' + (target ? ' kpi-link' : '');
    if (target) {
      box.type = 'button';
      box.setAttribute('data-kpi-target', target);
      box.title = '查看详情';
      box.addEventListener('click', function () { location.hash = target; });
    }
    var k = document.createElement('div'); k.className = 'k'; k.textContent = label;
    var v = document.createElement('div'); v.className = 'v num'; v.textContent = value;
    var d = document.createElement('div'); d.className = 'd muted'; d.textContent = sub || '';
    if (tech) { d.title = tech; }
    box.appendChild(k); box.appendChild(v); box.appendChild(d);
    return box;
  }

  /** 百分比：唯一实现在 v2/dom.js（未装配时内联同逻辑）。 */
  var pct = (typeof window !== 'undefined' && window.v2dom) ? window.v2dom.pct : function (used, total) {
    if (!(total > 0)) { return null; }
    return Math.min(100, Math.round(used / total * 100));
  };

  function renderStats(s) {
    var box = el('v2-cs-kpis');
    if (!box) { return; }
    box.textContent = '';
    // **未知 ≠ 0**：老版本服务端/部分能力未装配时响应会缺字段，此前一律 `|| 0`
    // ⇒ 页面把「未知」显示成确定的「0」（实测 /api/stats 只返回 disk_usage 时，
    // 文件数/活跃连接/请求/失败数 全部显示 0，用户以为系统真的空）。
    // 现在缺字段 ⇒ `—`（并给出 title 说明原因），只有真实 0 才显示 0。
    var du = (s && s.disk_usage) || null;
    var files = du && typeof du.total_files === 'number' ? du.total_files : null;
    var size = du && typeof du.total_size === 'number' ? du.total_size : null;
    overviewState.files = files == null ? 0 : files;
    var numOrDash = function (v) { return typeof v === 'number' && isFinite(v) ? String(v) : '—'; };
    // 读面契约：服务端标 partial ⇒ 这些数字是**偏小的近似值**，必须说清（否则用户拿它做配额决策）。
    var partialTag = (s && s.partial) ? '（统计不完整，实际可能更多）' : '';
    // 用户语言在前，技术口径收进 title（维护者 hover 仍可见，不再占用户视线）。
    box.appendChild(kpi('文件数', numOrDash(files),
      '已保存的文件' + partialTag,
      (s && s.partial && (s.partial_reasons || []).length)
        ? ('统计不完整：' + (s.partial_reasons || []).join('；'))
        : '口径：用户桶（不含 chunk/version/cloud 等内部桶）', '#/files'));
    box.appendChild(kpi('总大小', size == null ? '—' : fmt.formatSize(size),
      '文件占用空间' + partialTag,
      '口径：轻量遍历（disk_usage.total_size），不含回收站与历史版本'));
    box.appendChild(kpi('活跃连接', numOrDash(s && s.active_connections), '正在进行的连接',
      '口径：当前 HTTP 与隧道连接数', '#/console/audit'));
    var rc = (s && s.request_counts) || null;
    var rcSub = rc ? ('2xx ' + (rc['2xx'] || 0) + ' · 4xx ' + (rc['4xx'] || 0) + ' · 5xx ' + (rc['5xx'] || 0)) : '';
    box.appendChild(kpi('请求', numOrDash(rc && rc.total), rcSub, '', '#/console/audit'));
    // 累计吞吐（`files_uploaded`/`bytes_uploaded`/`files_downloaded`/`bytes_downloaded`）：
    // 服务端一直在返回这四个字段，v1/v2 都没展示 —— 概览只有「当前文件数」，看不到累计活动。
    // 缺字段时不渲染（不编造 0）。
    var upFiles = s && typeof s.files_uploaded === 'number' ? s.files_uploaded : null;
    var upBytes = s && typeof s.bytes_uploaded === 'number' ? s.bytes_uploaded : null;
    if (upFiles != null || upBytes != null) {
      var upSub = (upFiles != null ? (upFiles + ' files') : '—') +
        (upBytes != null ? (' · ' + fmt.formatSize(upBytes)) : '');
      box.appendChild(kpi('累计上传', upSub, '自服务启动以来的上传量', '', '#/files'));
    }
    var dnFiles = s && typeof s.files_downloaded === 'number' ? s.files_downloaded : null;
    var dnBytes = s && typeof s.bytes_downloaded === 'number' ? s.bytes_downloaded : null;
    if (dnFiles != null || dnBytes != null) {
      var dnSub = (dnFiles != null ? (dnFiles + ' files') : '—') +
        (dnBytes != null ? (' · ' + fmt.formatSize(dnBytes)) : '');
      box.appendChild(kpi('累计下载', dnSub, '自服务启动以来的下载量', '', '#/files'));
    }
    // 「近 1h 失败」在拿到数据前是**未知**（不是 0）：先占位 `—`，由 loadTrend 填真值。
    var trend = kpi('近 1h 失败', '—', '云任务失败数', '', '#/console/tasks?status=failed');
    trend.id = 'v2-cs-trend';
    box.appendChild(trend);

    var usage = el('v2-cs-storage');
    if (!usage) { return; }
    usage.textContent = '';
    // 同一族缺陷：`storage_usage` 缺字段时 `|| 0` 会把「未知」画成「已用 0 B」，
    // 而 `storage_user_files` 等分类行会显示 `0 B`（编造）。缺字段一律 `—`。
    var hasUsed = typeof (s && s.storage_usage) === 'number';
    var used = hasUsed ? s.storage_usage : 0;
    var max = Number(s && s.max_storage_bytes) || 0;
    var p = hasUsed ? pct(used, max) : null;
    var row = document.createElement('div');
    row.className = 'dr-row';
    var label = document.createElement('span');
    label.textContent = hasUsed
      ? (fmt.formatSize(used) + (max ? ' / ' + fmt.formatSize(max) : ' / 不限'))
      : ('—' + (max ? ' / ' + fmt.formatSize(max) : ' / 不限'));
    var pctText = document.createElement('span');
    pctText.className = 'muted num';
    pctText.textContent = p == null ? '—' : (p + '%');
    row.appendChild(label); row.appendChild(pctText);
    usage.appendChild(row);
    var bar = document.createElement('div');
    bar.className = 'bar' + (p != null && p >= 90 ? ' bad' : p != null && p >= 70 ? ' warn' : '')
      + (p == null ? ' unknown' : '');
    var fill = document.createElement('i');
    fill.style.width = (p == null ? 0 : p) + '%';
    bar.appendChild(fill);
    usage.appendChild(bar);
    // 磁盘实际水位（服务端 `disk_total` / `disk_free` / `disk_used`）。
    // 这三个字段**服务端一直在返回**，但 v2 概览从未展示 —— 用户只能看到「配额已用」，
    // 看不到「磁盘真的还剩多少」（配额 ≠ 物理盘，配额满时盘可能还很空，反之亦然）。
    // 缺字段（老版本服务端）时不渲染这一行（不编造 0）。
    var hasDisk = typeof (s && s.disk_total) === 'number' && s.disk_total > 0 &&
      typeof (s && s.disk_free) === 'number';
    if (hasDisk) {
      var diskRow = document.createElement('div');
      diskRow.className = 'dr-row';
      diskRow.style.fontSize = '12px';
      var diskK = document.createElement('span'); diskK.className = 'muted';
      diskK.textContent = '磁盘';
      var diskV = document.createElement('span'); diskV.className = 'num';
      diskV.textContent = fmt.formatSize(s.disk_total - s.disk_free) + ' / ' + fmt.formatSize(s.disk_total) +
        ' · ' + fmt.formatSize(s.disk_free) + ' free';
      diskV.title = '物理磁盘水位（与上面的配额用量是两回事）';
      diskRow.appendChild(diskK); diskRow.appendChild(diskV);
      usage.appendChild(diskRow);
    }
    [['用户文件', s.storage_user_files], ['分块', s.storage_chunked], ['版本', s.storage_versions], ['云端', s.storage_cloud]]
      .forEach(function (kv) {
        var r = document.createElement('div');
        r.className = 'dr-row';
        r.style.fontSize = '12px';
        var k = document.createElement('span'); k.className = 'muted'; k.textContent = kv[0];
        var v = document.createElement('span'); v.className = 'num';
        v.textContent = typeof kv[1] === 'number' ? fmt.formatSize(kv[1]) : '—';
        r.appendChild(k); r.appendChild(v);
        usage.appendChild(r);
      });
    // 统计快照时间（`scanned_at`）：服务端一直在返回，但 UI 从不显示 ——
    // 用户看到「已用 X」时无法判断这是**刚算的**还是**几小时前的**。
    // 这直接决定"数字可不可信"（与「未知≠0」同族）。
    var scanEl = el('v2-cs-scanned');
    if (scanEl) {
      var sa = s && s.scanned_at;
      var ts = sa ? Date.parse(sa) : NaN;
      if (!isNaN(ts)) {
        scanEl.hidden = false;
        scanEl.textContent = '统计快照：' + fmt.formatTime(ts) +
          '（磁盘水位实时；存储用量按快照）';
      } else {
        scanEl.hidden = true;
        scanEl.textContent = '';
      }
    }
    renderNextSteps();
  }

  /**
   * showTableLoading 在表格 body 放一行「加载中…」（跨全部列）。
   *
   * 为什么需要（2026-12-05）：console 的表格初始 tbody 为空且空态是 hidden ⇒ 数据到达前是
   * **纯空白**，与「确实没有数据」不可区分。加载态要显式，且与空态互斥。
   */
  /** 表格「加载中…」/清空：**唯一实现**在 v2/dom.js（2026-12-11 上移：9 个列表都要用）。 */
  function showTableLoading(tbodyId, cols) {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.showTableLoading) { d.showTableLoading(tbodyId, cols); }
  }

  function clearTableBody(tbodyId) {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.clearTableBody) { d.clearTableBody(tbodyId); }
  }

  function renderVolumes(body, userVolumesBody) {
    var tbody = el('v2-cs-volumes');
    if (!tbody) { return; }
    tbody.textContent = '';
    var list = (body && body.volumes) || [];
    list.forEach(function (v) {
      var tr = document.createElement('tr');
      var name = document.createElement('td'); name.className = 'mono'; name.textContent = v.name;
      var type = document.createElement('td'); type.textContent = v.type || '—';
      var mode = document.createElement('td'); mode.className = 'muted'; mode.textContent = v.mode || '—';
      var cap = document.createElement('td'); cap.className = 'r num';
      // capacity=0 语义是**不限**（不是零容量）——统一走 fmt.formatCapacity，避免两页两种呈现。
      cap.textContent = fmt.formatCapacity(v.capacity);
      var use = document.createElement('td'); use.className = 'r num';
      // `usage_known=false` ⇒ 没有权威用量来源 ⇒ 「未知」（不能显示 0 B，读作空卷）。与卷面板同一实现。
      use.textContent = fmt.formatUsage(v.usage, v.capacity, v.usage_known !== false);
      if (v.usage_known === false) { use.title = '该卷暂无用量来源'; }
      tr.appendChild(name); tr.appendChild(type); tr.appendChild(mode); tr.appendChild(cap); tr.appendChild(use);
      tbody.appendChild(tr);
    });
    // 「记录存在但装配失败」的用户卷：单独成行（名称 + 不可用 pill + 原因）。
    var disabled = ((userVolumesBody && userVolumesBody.volumes) || []).filter(function (v) {
      return v && v.state === 'disabled';
    });
    disabled.forEach(function (v) {
      var tr = document.createElement('tr');
      var name = document.createElement('td'); name.className = 'mono'; name.textContent = v.name;
      var pill = document.createElement('span');
      pill.className = 'pill pill-warn';
      pill.textContent = '不可用';
      pill.style.marginLeft = '6px';
      name.appendChild(pill);
      var type = document.createElement('td'); type.textContent = v.type || '—';
      var mode = document.createElement('td'); mode.className = 'muted'; mode.textContent = '—';
      var cap = document.createElement('td'); cap.className = 'r num'; cap.textContent = '—';
      var use = document.createElement('td');
      use.className = 'muted';
      use.style.fontSize = '11.5px';
      // 原因 → 可操作建议（共享模块 volHints，与老 UI 同一份措辞）；原文放 title。
      var tip = (typeof volHints !== 'undefined' && volHints && typeof volHints.disabledVolumeTip === 'function')
        ? volHints.disabledVolumeTip(v.reason) : '';
      use.textContent = tip || String(v.reason || '装配失败');
      use.title = String(v.reason || '');
      tr.appendChild(name); tr.appendChild(type); tr.appendChild(mode); tr.appendChild(cap); tr.appendChild(use);
      tbody.appendChild(tr);
    });
    var empty = el('v2-cs-volumes-empty');
    if (empty) { empty.hidden = list.length + disabled.length > 0; }
    overviewState.volumes = list.length + disabled.length;
    renderNextSteps();
  }

  function renderAudit(body) {
    var tbody = el('v2-cs-audit');
    if (!tbody) { return; }
    tbody.textContent = '';
    var list = (body && (body.entries || body.items)) || [];
    list.slice(0, 8).forEach(function (e) {
      var tr = document.createElement('tr');
      var ts = document.createElement('td'); ts.className = 'num muted';
      ts.textContent = e.ts ? fmt.formatTime(Date.parse(e.ts)) : '—';
      var action = document.createElement('td'); action.className = 'mono'; action.textContent = e.action || e.type || '—';
      var actor = document.createElement('td'); actor.textContent = e.actor || '—';
      var obj = document.createElement('td'); obj.className = 'mono'; obj.style.fontSize = '11.5px'; obj.textContent = e.object || '—';
      var res = document.createElement('td');
      var pill = document.createElement('span');
      // 结果样式与文案走**唯一实现**（v2/audit-console.js）：此前这里判 `'failed'`，而服务端
      // 的失败值是 `error` ⇒ 真正的失败被渲染成中性灰（看起来像没发生），且文案是英文。
      var A = (typeof window !== 'undefined') ? window.v2audit : null;
      pill.className = 'pill ' + (A && A.resultClass ? A.resultClass(e.result) : (e.result === 'success' ? 'pill-ok' : 'pill-bad'));
      pill.textContent = (A && A.resultLabel) ? A.resultLabel(e.result) : (e.result || '—');
      res.appendChild(pill);
      tr.appendChild(ts); tr.appendChild(action); tr.appendChild(actor); tr.appendChild(obj); tr.appendChild(res);
      tbody.appendChild(tr);
    });
    var empty = el('v2-cs-audit-empty');
    if (empty) { empty.hidden = list.length > 0; }
  }

  var pane = 'overview';
  var domainName = 'console';

  /**
   * paneSubtitleText 生成页副标题「域 / 分区」。
   *
   * 为什么从 **DOM** 取两个名字（2026-12-10 实测缺陷）：旧实现用 `v2i18n.text()`（= zh→en 查表，
   * **不看当前语言**）翻译中文常量，于是中文界面显示 `Console / shares`；分区名还取错了选择器
   * ⇒ 直接显示出内部键名 `shares`/`config`。顶部导航与左栏项由 i18n 渲染成**当前语言**，
   * 直接读它们的文本即为唯一来源。
   */
  function paneSubtitleText(domain, name) {
    // 域名的来源是顶部导航项的**标签 span**（导航项可能带计数徽标，整段 textContent 会读成「文件6」）。
    var nav = document.querySelector('.nav[data-route="' + domain + '"] [data-i18n]') ||
      document.querySelector('.nav[data-route="' + domain + '"]');
    var dn = nav ? txtOf(nav) : ((domain === 'system') ? '系统' : '控制台');
    // 左栏项静态 HTML 里带 `span.rail-ico`（`aria-hidden` 的图标字形）⇒ **必须取 `.rail-txt`**，
    // 否则副标题会变成「控制台 / ⚯分享链接」。
    var item = document.querySelector('.rail [data-cs="' + name + '"]');
    var lab = item ? (item.querySelector('.rail-txt') || item) : null;
    var sec = lab ? txtOf(lab) : name;
    return dn + ' / ' + sec;
  }

  /**
   * setPaneSubtitle 把「域 / 分区」写进页副标题。
   *
   * `dataset.dynamic` 标记 = 视图写入的真实值：i18n 的 `applyTexts` 不得用静态说明覆盖它
   * （否则切一次语言副标题就退回「/ 概览」，与当前分区矛盾）。
   */
  function setPaneSubtitle(domain, name) {
    var sub = el('v2-subtitle');
    if (!sub) { return; }
    sub.textContent = paneSubtitleText(domain, name);
    sub.dataset.dynamic = '1';
  }

  /** txtOf 取元素可见文本（压空白；忽略计数徽标这类纯数字）。 */
  function txtOf(e) {
    var s = (e && e.textContent) ? e.textContent : '';
    return s.replace(/\s+/g, ' ').trim();
  }

  var lastPaneName = null;

  /**
   * restorePaneFocus 在**分区切换**后把焦点交给新分区（2026-12-11 实测）。
   *
   * 只处理「焦点确实丢了」的情况（activeElement 是 body 或落在已隐藏的 pane 里）：
   * 鼠标点左栏时焦点在 rail 按钮上（可见）⇒ 不动，避免抢焦点。
   */
  function restorePaneFocus(name, domain) {
    var prev = lastPaneName;
    lastPaneName = name;
    if (prev === null || prev === name) { return; }
    var ae = document.activeElement;
    // 也算「丢了」：焦点停在**页面标题**上（上一步跨域跳转刚把它放过去，或首屏程序性焦点）。
    // 否则「g c 然后 Alt+→」会把焦点一直留在标题上，用户连按几次都不知道自己在哪个分区。
    var onTitle = !!ae && ae.id === 'v2-title';
    var lost = !ae || ae === document.body || onTitle ||
      (ae.closest && ae.closest('[data-cspane][hidden]'));
    if (!lost) { return; }
    var paneEl = document.querySelector('.panel[data-panel="' + domain + '"] [data-cspane="' + name + '"]');
    if (!paneEl) { return; }
    // 目标必须**此刻可见**：跨域跳转时 shell 可能还没把本域 panel 显示出来，
    // 对隐藏元素 focus() 会被浏览器丢弃 ⇒ 焦点反而掉到 <body>（实测 g c 后为 BODY）。
    var head = paneEl.querySelector('.toolbar b, .toolbar h3, b, h3');
    var target = null;
    if (head && head.getClientRects().length) { target = head; }
    else if (paneEl.getClientRects().length) { target = paneEl; }
    else { target = el('v2-title'); }   // 兜底：页面标题恒可见
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (target && d && d.focusRegion) { d.focusRegion(target); }
  }

  function setPane(name, params, fromHash) {
    var domain = domainOf(name) || 'console';
    pane = name;
    domainName = domain;
    if (name === 'tasks') { applyTaskParams(params); }
    if (name === 'issues') {
      applyIssueParams(params);
      // 从深链进来时**规整 URL**：空参数（`q=`）与非法状态值不留在地址里
      // （「默认值不入 URL」；否则分享出去的链接带着一堆无效参数）。
      if (fromHash) { syncIssueHash(); }
    }
    if (!fromHash) {
      try { history.replaceState(null, '', paneHash(name)); } catch (e) { /* file:// */ }
    }
    // 只切换**本域**的 pane（两域 pane 都带 data-cspane，必须按域限定，否则跨域互斥失效）。
    Array.prototype.forEach.call(document.querySelectorAll('.panel[data-panel="' + domain + '"] [data-cspane]'), function (p) {
      p.hidden = p.getAttribute('data-cspane') !== name;
    });
    // 页副标题 = 「域 / 分区」（单一位置标签：此前副标题恒为「/ 概览」而另有一条面包屑显示
    // 「控制台 / 分享链接」，同一处两个说法且副标题是错的）。
    if (domain === 'console' || domain === 'system') { setPaneSubtitle(domain, name); }
    // 分区切换后焦点归位（2026-12-11 实测）：旧 pane 被 hidden ⇒ 焦点掉回 <body>。
    restorePaneFocus(name, domain);
    // 左栏高亮交给唯一实现（两域共用；传输页无左栏 ⇒ 跳过，避免把控制台的高亮清掉）。
    if (domain !== 'transfer' && typeof window !== 'undefined' && window.v2sectionRail) {
      window.v2sectionRail.syncCurrent(name);
      window.v2sectionRail.close(false);
    }
    if (name === 'overview') { load(); }
    if (name === 'tasks') { loadTasks(); }
    if (name === 'issues') { loadIssues(); }
    // 审计筛选已进 URL：分区切换时把参数回填进表单（刷新/后退/分享都要还原）。
    if (name === 'audit' && window.v2audit) { window.v2audit.init(params); }
    if (name === 'config' && window.v2config) { window.v2config.init(); }
    if (name === 'notify' && window.v2notify) { window.v2notify.init(); }
    if (name === 'verify' && window.v2verify) { window.v2verify.init(); }
    if (name === 'access' && window.v2access) { window.v2access.init(); }
    if (name === 'volumes' && window.v2volumes) { window.v2volumes.init(); }
    if (name === 'cache' && window.cachePools) { window.cachePools.init(); }
    if (name === 'cache' && !window.cachePools) {
      // 缓存池分区在 cache-pools.js 缺失时不能静默空白：显式提示（排障入口）。
      var cpEmpty = el('v2-cp-empty');
      if (cpEmpty) { cpEmpty.hidden = false; }
    }
    if (name === 'shares' && window.v2shares) { window.v2shares.init(); }
    if (name === 'mesh' && window.v2mesh) { window.v2mesh.initMesh(); }
    if (name === 'hub' && window.v2mesh) { window.v2mesh.initHub(); }
  }

  /**
   * 任务表状态：**服务端过滤 + 服务端排序 + 服务端分页**（2026-12-05 重做）。
   *
   * 此前 `all` 是"已取回的前 200 条"，q/status/vol/size 与排序、分页全在前端做 ——
   * 一旦任务超过 200 条，筛选/排序/计数都只对那个子集成立（"假筛选"），用户看到的是错的结论。
   * 现在：过滤、排序、分页都由服务端在**全量**上完成，前端只渲染 `items` 与 `total`。
   */
  var tasks = {
    items: [], total: 0, hasTotal: true, volumeCounts: {}, selected: Object.create(null),
    q: '', status: '', vol: '', size: '', sort: 'updated', order: 'desc', page: 1, pageSize: 50
  };
  var SIZE_RANGES = {
    'lt100m': [0, 100 * 1024 * 1024],
    '100m-1g': [100 * 1024 * 1024, 1024 * 1024 * 1024],
    '1g-10g': [1024 * 1024 * 1024, 10 * 1024 * 1024 * 1024],
    'gt10g': [10 * 1024 * 1024 * 1024, Number.MAX_SAFE_INTEGER]
  };

  /**
   * sizeQuery 把体积下拉的取值翻译成**服务端**参数。
   *
   * 为什么不再在前端比较：前端只能过滤"已取回的一页"（假筛选）。服务端接受
   * `min_size`/`max_size`（区间，上界不含）与 `unknown_size=1`（未知大小是独立筛选项，
   * 不参与区间判定 —— 把 0 当成"小于 100 MiB"是编造结论）。
   */
  function sizeQuery(size) {
    if (!size) { return ''; }
    if (size === 'unknown') { return '&unknown_size=1'; }
    var r = SIZE_RANGES[size];
    if (!r) { return ''; }
    var qs = '&min_size=' + r[0];
    // MAX_SAFE_INTEGER 表示"无上界"⇒ 不传 max_size（服务端 >0 才生效）。
    if (r[1] < Number.MAX_SAFE_INTEGER) { qs += '&max_size=' + r[1]; }
    return qs;
  }

  var CS_ORDER = ['overview', 'tasks', 'issues', 'audit', 'config', 'notify', 'verify', 'access', 'volumes', 'cache', 'mesh', 'hub', 'shares'];

  /** resetTaskScroll 翻页/筛选/排序后把任务表滚回顶部（内容整体被替换，停在底部会让人以为没生效）。 */
  function resetTaskScroll() {
    var tbody = el('v2-cs-tasks');
    var table = tbody ? tbody.closest('table') : null;
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (table && d && d.scrollListIntoView) { d.scrollListIntoView(table); }
  }

  function renderTaskGroups() {
    var box = el('v2-cs-tasks-groups');
    if (!box) { return; }
    box.textContent = '';
    // 计数来自**服务端全量统计**（`volume_counts`，忽略卷过滤本身）—— 前端只能数当前页，
    // 那会让"全部卷 12 / 未指定卷 0"随翻页变化（假计数）。
    var counts = { '': tasks.total };
    Object.keys(tasks.volumeCounts || {}).forEach(function (k) {
      counts[k] = tasks.volumeCounts[k];
    });
    var add = function (value, label, n) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'chip';
      b.setAttribute('data-vol', value);
      b.setAttribute('aria-pressed', tasks.vol === value ? 'true' : 'false');
      b.textContent = label + ' ' + n;
      b.addEventListener('click', function () {
        tasks.vol = value; tasks.page = 1;
        renderTaskGroups(); renderTaskRows(); syncTaskHash(); loadTasks(); resetTaskScroll();
      });
      box.appendChild(b);
    };
    add('', '全部卷', counts[''] || 0);
    Object.keys(counts).forEach(function (v) {
      if (v === '') { return; }
      add(v, v === '__none__' ? '未指定卷' : v, counts[v]);
    });
  }

  /** renderPager 用**服务端** `total` 渲染页码（clientTotal 已被服务端过滤取代）。 */
  // lastTaskPagerKey：上一次渲染的分页指纹（仅用于判断「页真的变了」⇒ 才播报）。
  var lastTaskPagerKey = null;
  // pendingFilterAnnounce：筛选/排序变更后，等**新数据回来**再播报（"已筛选，共 N 项"）。
  // 为什么（2026-12-07，人工使用体验 / 无障碍）：改筛选后表格整块替换、分页也可能回到第 1 页，
  // 但若总条数恰好没变（或用户改的是排序），`renderPager` 的指纹判据不会触发 ⇒ 读屏用户听不到任何反馈。
  var pendingFilterAnnounce = false;

  function renderPager() {
    var label = el('v2-cs-tasks-page');
    var prev = el('v2-cs-tasks-prev');
    var next = el('v2-cs-tasks-next');
    var pages = Math.max(1, Math.ceil(tasks.total / tasks.pageSize));
    if (tasks.page > pages) { tasks.page = pages; }
    var pagerText = '';
    if (!tasks.hasTotal) {
      var I = (typeof window !== 'undefined') ? window.v2i18n : null;
      pagerText = (I && I.tp) ? I.tp('已加载 {{n}} 项', { n: tasks.items.length }) : ('已加载 ' + tasks.items.length + ' 项');
    } else if (window.v2i18n && window.v2i18n.pagingText) {
      pagerText = window.v2i18n.pagingText(tasks.page, pages, tasks.total);
    }
    if (label) { label.textContent = pagerText; }
    // 页变化才播报（首屏不播：加载即读标题，重复反而吵）。
    var key = tasks.page + '/' + pages + '/' + tasks.total;
    if (pendingFilterAnnounce && pagerText) {
      // 筛选/排序已生效：播报「已按筛选显示，第 X / Y 页 · 共 N 项」。
      announce('筛选已应用：' + pagerText);
      pendingFilterAnnounce = false;
    } else if (lastTaskPagerKey !== null && key !== lastTaskPagerKey && pagerText) {
      announce(pagerText);
    }
    lastTaskPagerKey = key;
    // 禁用态必须能自解释（既有规则）：灰掉的箭头不说原因，用户不知道是「到边界」，
    // 还是「正在加载 / 分页未启用」（2026-12-12 实测：两页分页器的不可用按钮都没有 title）。
    var PV = (typeof window !== 'undefined') ? window.v2i18n : null;
    var tip = function (tpl) { return (PV && PV.tp) ? PV.tp(tpl, {}) : tpl; };
    if (prev) {
      prev.disabled = tasks.page <= 1;
      if (prev.disabled) { prev.setAttribute('title', tip('已在第一页')); }
      else { prev.removeAttribute('title'); }
    }
    if (next) {
      next.disabled = tasks.page >= pages;
      if (next.disabled) { next.setAttribute('title', tip('已是最后一页')); }
      else { next.removeAttribute('title'); }
    }
  }

  /**
   * selectedTaskList 用**选中 id → 状态**映射判断（不再局限当前页）。
   *
   * 2026-12-06（人工使用体验）：分页上移到服务端后，此前每次 `loadTasks()` 都会把选择清空 ——
   * 用户勾了几项、翻页看其余任务，选择就**静默消失**，批量操作会少作用于几条（很危险）。
   * 现在选择跨页保留，并在工具条显示「已选 N 项 · 清空选择」。
   */
  function selectedIds() { return Object.keys(tasks.selected || {}); }

  /** selectedStatusList 返回 [{id, status}]（状态用于按钮可用性与批量动作的资格判定）。 */
  function selectedStatusList() {
    var out = [];
    var sel = tasks.selected || {};
    Object.keys(sel).forEach(function (id) { out.push({ id: id, status: sel[id] }); });
    return out;
  }

  /**
   * resolveSelectedTasks 取回被选中任务的**完整对象**（用于批量动作）。
   *
   * 当前页已有的直接用；跨页选中的再拉一次全量（`limit=0`）按 id 取 —— 只有点批量动作时才会发生，
   * 且能拿到 `actions` plan（`pickRetryAction` 依赖它选对动作，不能拿半截对象去猜）。
   */
  function resolveSelectedTasks() {
    var ids = selectedIds();
    if (!ids.length) { return Promise.resolve([]); }
    var have = Object.create(null);
    tasks.items.forEach(function (t) { have[t.id] = t; });
    var missing = ids.filter(function (id) { return !have[id]; });
    var pick = function (map) {
      return ids.map(function (id) { return map[id]; }).filter(Boolean);
    };
    if (!missing.length) { return Promise.resolve(pick(have)); }
    return api.json('GET', '/api/cloud/tasks?limit=0').then(function (body) {
      var map = Object.create(null);
      ((body && (body.tasks || body.items)) || []).forEach(function (t) { map[t.id] = t; });
      return pick(map);
    });
  }

  /**
   * announce 向读屏播报一条状态（复用 `#v2-live`，`role=status aria-live=polite`）。
   *
   * 为什么（2026-12-07，人工使用体验 / 无障碍）：翻页/切筛选后表格内容整块替换，
   * **焦点仍在按钮上，文档也没变** ⇒ 读屏用户不知道「现在是第几页、共多少项」，
   * 只能靠重新从头浏览表格来确认（WCAG 4.1.3 状态可感知）。
   */
  /** 播报唯一实现在 `v2dom.announce`（此处只做别名，避免同一语义多份实现）。 */
  function announce(text) {
    var d = (typeof window !== 'undefined') ? window.v2dom : null;
    if (d && d.announce) { d.announce(text); return; }
    var live = el('v2-live');
    if (live) { live.textContent = text; }
  }

  function syncTaskActions() {
    var sel = selectedStatusList();
    var canRetry = sel.some(function (t) { return t.status === 'failed' || t.status === 'cancelled'; });
    var canCancel = sel.some(function (t) { return t.status === 'pending' || t.status === 'downloading'; });
    // 禁用态必须**说明原因**（2026-12-07，人工使用体验）：此前只是把按钮置灰，
    // 用户勾了几个任务后按钮仍不可点、也不知道为什么（"我明明选了"）。
    var explain = function (btn, enabled, whyEmpty, whyNoMatch) {
      if (!btn) { return; }
      btn.disabled = !enabled;
      if (enabled) { btn.removeAttribute('title'); return; }
      btn.title = sel.length === 0 ? whyEmpty : whyNoMatch;
    };
    explain(el('v2-cs-tasks-retry'), canRetry,
      '先勾选任务（可跨页）', '所选任务里没有「失败 / 已取消」的');
    explain(el('v2-cs-tasks-cancel'), canCancel,
      '先勾选任务（可跨页）', '所选任务里没有「排队中 / 进行中」的');
    // 选择条：跨页选择必须可见（否则用户不知道"已选 3 项"里有两项在别的页）。
    var label = el('v2-cs-tasks-sel');
    var clear = el('v2-cs-tasks-sel-clear');
    var n = sel.length;
    if (label) {
      label.hidden = n === 0;
      // 用 i18n 的数字模板（`已选 # 项`）：英文模式下显示「3 selected」，
      // 而不是把中文拼进页面（运行期 e2e `TestV2I18n_*` 会抓）。
      var selTxt = n > 0 ? ('已选 ' + n + ' 项') : '';
      label.textContent = (selTxt && window.v2i18n && window.v2i18n.tp) ? window.v2i18n.tp(selTxt) : selTxt;
    }
    if (clear) { clear.hidden = n === 0; }
  }

  /**
   * setChipCount 写传输页状态 chip 的计数，并给整个 chip 一个可读名。
   *
   * 为什么在控制台这里（2026-12-09 片 4）：任务表已归传输页，但**引擎仍在本文件**；
   * chip 的计数必须与表格同源（同一份 `tasks.items`/`tasks.total`），否则两处会漂移。
   * `aria-label` 说明「是任务数」（读屏不会把裸数字当按钮名的一部分），`+` 用 title 解释。
   */
  function setChipCount(chipId, numId, n, name) {
    var num = el(numId);
    var chip = el(chipId);
    if (!num || !chip) { return; }
    var partial = tasks.total > 0 && tasks.items.length < tasks.total;
    var text = partial ? (n + '+') : String(n);
    num.textContent = text;
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    var tpl = '{{name}}：{{n}} 个任务';
    chip.setAttribute('aria-label', (I && I.tp) ? I.tp(tpl, { name: name, n: text }) : tpl);
    if (partial) { chip.title = '数字后带 + 表示只统计了已加载的任务（还有更多未加载）'; }
    else { chip.removeAttribute('title'); }
  }

  /**
   * syncTaskSelectAll 同步表头「全选当前页任务」的三态。
   *
   * 为什么需要（2026-12-10 实测缺陷）：任务表**根本没有全选**，而 `Ctrl+A` 在传输页却去勾
   * 文件表的隐藏复选框（`#v2-select-all`）并播报「已全选」——用户以为选中了任务，其实什么都没变。
   * 现在：表头有真正的全选；三态（全选 / 部分 / 未选）由当前页 `tasks.items` 计算。
   */
  function syncTaskSelectAll() {
    var all = el('v2-cs-tasks-all');
    if (!all) { return; }
    var list = tasks.items || [];
    var picked = list.filter(function (t) { return tasks.selected && tasks.selected[t.id]; }).length;
    all.checked = list.length > 0 && picked === list.length;
    all.indeterminate = picked > 0 && picked < list.length;
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    var tpl = '全选当前页任务（共 {{n}} 项）';
    var txt = (I && I.tp) ? I.tp(tpl, { n: list.length }) : tpl;
    all.setAttribute('aria-label', txt);
  }

  function renderTaskRows() {
    var tbody = el('v2-cs-tasks');
    if (!tbody) { return; }
    // **行焦点跨重渲染保留**（2026-12-11 实测缺陷）：传输页 5s 轮询整体重建行，
    // 键盘用户刚定位到第 N 行，下一轮刷新就掉回 <body>、`j` 又从第 1 行开始。
    var kDom = (typeof window !== 'undefined') ? window.v2dom : null;
    // 记录「哪一行 + 行内哪个控件」：轮询重渲染后要回到**同一个按钮**，而不是降级成整行。
    var keepRow = (kDom && kDom.captureRowFocus) ? kDom.captureRowFocus(tbody, 'data-task-id') : null;
    renderTaskGroups();
    renderPager();
    var list = tasks.items;
    tasks.selected = tasks.selected || Object.create(null);
    window.v2cloudTable.render(tbody, list, {
      selectable: true,
      isSelected: function (t) { return !!tasks.selected[t.id]; },
      onToggle: function (t, on) {
        if (on) { tasks.selected[t.id] = t.status; } else { delete tasks.selected[t.id]; }
        syncTaskActions();
        syncTaskSelectAll();
      },
      onDetail: showTaskDetail,
      onPreview: function (t) {
        if (window.v2preview && window.v2preview.openCloudTask) {
          window.v2preview.openCloudTask(t.id, t.filename);
        }
      },
      onAction: function (kind, t) {
        // **返回 Promise**：任务行按钮的在途保护（禁用 + 短路重复点击）依赖它。
        var done = function (ok, e) {
          if (ok) { if (window.v2toast) { window.v2toast('ok', '已处理任务'); } loadTasks(); }
          else if (window.v2toast) { window.v2toast('bad', errText(e, '操作'), errTech(e)); }
        };
        // `retry_from_url` 需要用户补 URL（服务端 plan 里唯一 needs_url 的动作）：
        // 用 v2 对话框 + 本地即时校验；回调**返回 Promise**（框保持打开、Ok 禁用、失败显示在框内）。
        if (kind === 'retry_from_url') {
          if (!window.v2confirm) { return Promise.resolve(); }
          return window.v2confirm.open({
            title: '换链接重试',
            message: '输入新的下载链接（同名文件；断点可能不适用）',
            label: '下载链接',
            okText: '重试',
            mode: 'input',
            validate: function (v) {
              if (!/^https?:\/\//i.test(v)) { return '链接必须以 http:// 或 https:// 开头'; }
              return '';
            }
          }, function (url) {
            // 与下方同一纪律：失败必须让 Promise **reject**，框才保持打开并显示原因。
            return window.v2cloudTable.perform(kind, t, api, function (ok, e) {
              done(ok, e);
              if (!ok) { throw (e instanceof Error ? e : new Error(String((e && e.message) || e))); }
            }, url);
          });
        }
        // 返回**会被拒绝**的 Promise：v2confirm 的 run 只有在 reject 时才保持框打开并在框内显示原因
        //（`perform` 内部把失败 catch 掉了 ⇒ 直接返回它会让框"成功关闭"，用户看不到原因）。
        return window.v2cloudTable.perform(kind, t, api, function (ok, e) {
          done(ok, e);
          if (!ok) { throw (e instanceof Error ? e : new Error(String((e && e.message) || e))); }
        });
      }
    });
    syncTaskSelectAll();
    // 空态要区分「真的没有任务」与「筛选后无结果」（后者不能写「暂无云端任务」）。
    var empty = el('v2-cs-tasks-empty');
    if (empty) {
      // 守卫与调用写在同一行/同一表达式里（门禁按行扫描 window.v2dom）。
      var tDom = (typeof window !== 'undefined') ? window.v2dom : null;
      var tHint = (tDom && tDom.emptyFilterHint)
        ? tDom.emptyFilterHint('任务', {
          query: tasks.q,
          filtered: !!(tasks.status || tasks.vol || tasks.size),
          onClear: clearTaskFilters
        })
        : null;
      if (tHint && tDom) { tDom.applyEmptyHint(empty, tHint); }
      empty.hidden = list.length > 0;
    }
    // 传输页状态 chip：与表格**同源**统计（失败/已完成按条目，进行中 = 其余）。
    var cnt = { running: 0, failed: 0, completed: 0 };
    tasks.items.forEach(function (t) {
      var st = t && t.status;
      if (st === 'failed') { cnt.failed += 1; }
      else if (st === 'completed') { cnt.completed += 1; }
      else { cnt.running += 1; }
    });
    setChipCount('v2-tf-all-chip', 'v2-tf-all', tasks.total || 0, '全部');
    setChipCount('v2-tf-running-chip', 'v2-tf-running', cnt.running, '进行中');
    setChipCount('v2-tf-failed-chip', 'v2-tf-failed', cnt.failed, '失败');
    setChipCount('v2-tf-completed-chip', 'v2-tf-completed', cnt.completed, '已完成');
    // 传输页副标题（此前由 transfer 的 summarize 提供）：任务数 / 进行中数，随引擎更新。
    if ((window.location.hash || '').indexOf('#/transfer') === 0) {
      try {
        document.dispatchEvent(new CustomEvent('v2:subtitle', {
          detail: { route: 'transfer', text: '/ ' + (tasks.total || 0) + ' 个任务 · ' + cnt.running + ' 进行中' }
        }));
      } catch (e) { /* 忽略 */ }
    }
    syncTaskActions();
    if (kDom && kDom.restoreRowFocus) { kDom.restoreRowFocus(tbody, 'data-task-id', keepRow); }
  }

  function loadTasks() {
    if (!el('v2-cs-tasks')) { return Promise.resolve(); }
    // 只在**还没有行**时放「加载中…」：轮询每 5s 清空再填会闪，且任务表切换分区时首帧是空白。
    var tDomL = (typeof window !== 'undefined') ? window.v2dom : null;
    if (tDomL && tDomL.loadingState) { tDomL.loadingState('v2-cs-tasks', 'v2-cs-tasks-empty', 6); }
    var tok = latestToken('console:tasks');
    // **过滤 / 排序 / 分页全部在服务端**（2026-12-05 重做）：此前只取前 200 条，q/status/卷/大小
    // 与排序、分页都在前端做 —— 任务一多，结论就只对那个子集成立（假筛选）。
    var offset = Math.max(0, (tasks.page - 1) * tasks.pageSize);
    var qs = '/api/cloud/tasks?limit=' + tasks.pageSize +
      (offset > 0 ? ('&offset=' + offset) : '') +
      '&sort=' + encodeURIComponent(tasks.sort) + '&order=' + encodeURIComponent(tasks.order) +
      (tasks.status ? ('&status=' + encodeURIComponent(tasks.status)) : '') +
      (tasks.vol ? ('&vol=' + encodeURIComponent(tasks.vol)) : '') +
      sizeQuery(tasks.size) +
      (tasks.q ? ('&q=' + encodeURIComponent(tasks.q)) : '');
    return api.json('GET', qs)
      .then(function (body) {
             if (tok.stale()) { return; }
        tasks.items = (body && (body.tasks || body.items)) || [];
        // 服务端**没给 total**（旧版/异常路径）时不得编造「共 N 项」：记 hasTotal=false，
        // 分页文案退化为「已加载 N 项」（与 v2/paging.js 的 partial 语义一致）。
        tasks.hasTotal = !!(body && typeof body.total === 'number');
        tasks.total = tasks.hasTotal ? body.total : tasks.items.length;
        tasks.volumeCounts = (body && body.volume_counts) || {};
        // 越界（任务被删/过滤后变少）⇒ 回到末页重取一次。
        if (!tasks.items.length && tasks.page > 1 && tasks.total > 0) {
          tasks.page = Math.max(1, Math.ceil(tasks.total / tasks.pageSize));
          return loadTasks();
        }
        // **不清空选择**（跨页保留）：清空会让人在翻页后以为勾选还在、实际批量动作少作用于几条。
        renderTaskRows();
      })
      .catch(function (e) {
      // `boxId` 走 opts：分区内就地显示（切到该分区才看得见），与概览横幅互不干扰。
      banner('warn', errText(e, '云端任务加载'), errTech(e),
        { boxId: 'v2-cs-tasks-state', retry: function () { loadTasks(); } });
    });
  }

  /**
   * 渲染任务详情：**阶段条 + 固定字段栅格 + 原始 JSON**（此前 v2 只有裸 JSON）。
   *
   * 复用 cloud-tasks.js 的唯一实现（`ctDetailFields`/`ctStageBarHtml`/`ctArtifactsBadgeHtml`/
   * `ctLocationText`/`ctRawJson`）：阶段序列、字段口径、落点文案只有一份，避免 v2 另造一套
   * （历史问题：v1 有阶段条、v2 没有 ⇒ 用户看不到「解析/下载/校验/转存」进度）。
   */
  // lastDetailResp：最近一次任务详情的原始响应。
  // 为什么缓存：阶段名按**当前语言**在渲染期取（`ctStageName`）⇒ 切语言后必须重渲染，
  // 否则详情里还留着切换前那一种语言（实测：切到 en 后阶段条仍是「✓ 解析」）。
  var lastDetailResp = null;

  function renderTaskDetail(resp) {
    lastDetailResp = resp || null;
    var body = el('v2-cs-tasks-detail-body');
    var pre = el('v2-cs-tasks-detail-json');
    if (!body || !pre) { return; }
    // cloud-tasks.js 是 classic script：这些纯函数在**全局作用域**（window.ctXxx），
    // 不挂在某个命名空间对象上（module.exports 只服务 Node 单测）。
    var ct = window;
    if (typeof ct.ctDetailFields === 'function') {
      var head = '';
      if (typeof ct.ctStageBarHtml === 'function') { head += ct.ctStageBarHtml(resp); }
      if (typeof ct.ctArtifactsBadgeHtml === 'function') { head += ct.ctArtifactsBadgeHtml(resp); }
      // 转义用 cloud-tasks.js 的 ctEsc（同一实现；不存在时退回本地最小转义，绝不裸插）。
      var escHtml = (typeof ct.ctEsc === 'function') ? ct.ctEsc : function (v) {
        return String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;')
          .replace(/>/g, '&gt;').replace(/"/g, '&quot;');
      };
      var rows = ct.ctDetailFields(resp).map(function (f) {
        return '<tr><th class="ct-k">' + escHtml(f.label) + '</th><td class="ct-v">' +
          (f.html ? f.value : escHtml(f.value)) + '</td></tr>';
      }).join('');
      // 渐进指标区（v1 已有、v2 此前缺失）：速率曲线 / 预计剩余 / 阶段时间轴 / **分块进度矩阵**。
      // 分块矩阵复用 cloud-tasks.js 的 `ctBlockMatrixHtml`（P2 起它内部走共享 progress-grid 适配器），
      // 因此云端与缓存网格的状态语义一致，不再各自维护一套颜色/状态推导。
      var metrics = '';
      if (typeof ct.ctBlockMatrixHtml === 'function') {
        metrics += '<div><span class="ct-metric-label">分块进度</span><span class="ct-matrix-slot">' +
          ct.ctBlockMatrixHtml(resp.chunks) + '</span></div>';
      }
      if (typeof ct.ctStageTimelineHtml === 'function') {
        metrics += '<div><span class="ct-metric-label">阶段时间轴</span><span class="ct-timeline-slot">' +
          ct.ctStageTimelineHtml(resp.progress_samples) + '</span></div>';
      }
      body.innerHTML = '<div class="ct-detail-wrap"><div class="ct-detail-head">' + head + '</div>' +
        '<table class="ct-kv"><tbody>' + rows + '</tbody></table>' +
        (metrics ? '<div class="ct-detail-metrics">' + metrics + '</div>' : '') +
        '</div>';
      body.hidden = false;
    } else {
      body.hidden = true; // 纯函数未加载（脚本顺序异常）⇒ 只给 JSON，不伪造栅格
    }
    pre.textContent = JSON.stringify(resp, null, 2);
  }

  function showTaskDetail(t) {
    var box = el('v2-cs-tasks-detail');
    var pre = el('v2-cs-tasks-detail-json');
    var body = el('v2-cs-tasks-detail-body');
    if (!box || !pre) { return; }
    // **点击即反馈**（2026-12-11 实测）：此前 `box.hidden = false` 要等响应回来才执行 ——
    // 慢后端/外部卷下点「详情」几秒内什么都没有，用户会重复点。
    pre.textContent = '加载中…';
    pre.title = '';
    // 栅格必须清掉：否则会显示**上一条任务**的字段（张冠李戴）。
    if (body) { body.hidden = true; body.innerHTML = ''; }
    box.hidden = false;
    api.json('GET', '/api/cloud/tasks/' + encodeURIComponent(t.id))
      .then(function (resp) {
        renderTaskDetail(resp || {});
        box.hidden = false;
      })
      .catch(function (e) {
        // 失败 ≠ 上一条任务的详情：清掉栅格，只留错误文本。
        if (body) { body.hidden = true; body.innerHTML = ''; }
        pre.textContent = errText(e, '读取');
        pre.title = errTech(e);
        box.hidden = false;
      });
  }

  /**
   * 批量执行任务动作。
   *
   * **走服务端批量端点**（`POST /api/cloud/tasks/actions/batch`，上限 50）：此前是前端串行
   * N 次单条请求 —— N 个任务 = N 次往返，且每条的可用性判据由前端猜。
   * 服务端批量端点逐项串行执行并回**逐项结果**，前端只负责分组与展示。
   *
   * 分组规则：`cancel` 走单条端点（批量端点只接受 6 种 plan 动作）；其余动作按
   * **服务端 plan 里该任务实际可用的动作**分组（同组一次批量请求）。
   *
   * @returns {Promise<number>} 成功条数
   */
  function batchTasks(kind) {
    // 先取回被选中任务的**完整对象**（可能跨页 ⇒ 需要时补一次全量请求），再按资格过滤。
    return resolveSelectedTasks().then(function (all) {
      return runBatchTasks(kind, all);
    });
  }

  function runBatchTasks(kind, all) {
    var target = (all || []).filter(function (t) {
      return kind === 'retry' ? (t.status === 'failed' || t.status === 'cancelled') : (t.status === 'pending' || t.status === 'downloading');
    });
    if (!target.length) { return Promise.resolve(0); }
    recordOp(kind === 'retry' ? '批量重试 {{n}} 项（提交中）' : '批量取消 {{n}} 项（提交中）', { n: target.length });

    if (kind === 'cancel') {
      // 批量端点不支持 cancel ⇒ 串行单条（保持既有语义，改由服务端校验状态）。
      var chain = Promise.resolve();
      var doneCancel = 0;
      var cancelFails = [];
      target.forEach(function (t) {
        chain = chain.then(function () {
          return window.v2cloudTable.perform('cancel', t, api, function (ok) {
            if (ok) { doneCancel += 1; } else { cancelFails.push({ task_id: t.id, ok: false, error: tpText('取消失败') }); }
          });
        });
      });
      return chain.then(function () {
        finishBatch('批量取消', doneCancel, target.length, cancelFails);
        return doneCancel;
      });
    }

    // 重试：按**服务端 plan 给出的动作**分组（没有 plan 时回落 retry_download）。
    var groups = Object.create(null);
    target.forEach(function (t) {
      var act = pickRetryAction(t);
      (groups[act] = groups[act] || []).push(t.id);
    });
    var acts = Object.keys(groups);
    var chain2 = Promise.resolve({ ok: 0, total: 0, fails: [] });
    acts.forEach(function (act) {
      chain2 = chain2.then(function (acc) {
        var ids = groups[act].slice(0, 50); // 与端点上限一致；超出部分提示分次
        return api.json('POST', '/api/cloud/tasks/actions/batch', {
          body: new TextEncoder().encode(JSON.stringify({ action: act, ids: ids })),
          contentType: 'application/json'
        }).then(function (res) {
          var results = (res && res.results) || [];
          results.forEach(function (r) {
            acc.total += 1;
            if (r && r.ok) { acc.ok += 1; } else {
              // 保留 task_id：只说「首个原因」的话，用户不知道**是哪一条**失败（2026-12-13 实测）。
              acc.fails.push({ task_id: (r && r.task_id) || '', ok: false, error: (r && r.error) || '未知错误' });
            }
          });
          if (groups[act].length > ids.length) {
            acc.fails.push('另有 ' + (groups[act].length - ids.length) + ' 项超出单次上限 50，请分次执行');
          }
          return acc;
        }, function (e) {
          acc.total += ids.length;
          acc.fails.push(act + '：' + (e.message || e));
          return acc;
        });
      });
    });
    return chain2.then(function (acc) {
      finishBatch('批量重试', acc.ok, acc.total, acc.fails);
      return acc.ok;
    });
  }

  /** 取该任务在服务端 plan 里的**重试动作**（无 plan / 无重试项时回落 retry_download）。 */
  function pickRetryAction(t) {
    if (Array.isArray(t && t.actions)) {
      for (var i = 0; i < t.actions.length; i += 1) {
        var a = t.actions[i];
        if (!a || a.disabled || !a.action) { continue; }
        if (a.action === 'retry_download' || a.action === 'retry_transfer' ||
            a.action === 'retry_transfer_overwrite' || a.action === 'rotate_source') {
          if (a.action === 'retry_transfer_overwrite') { continue; } // 破坏性动作不进批量
          return a.action;
        }
      }
    }
    return 'retry_download';
  }

  /** 批量结束的统一收尾：toast（含首个失败原因）+ 最近操作 + 刷新。 */
  function finishBatch(label, ok, total, fails) {
    // 文案保持既有「已处理 x/y 个任务」口径（e2e 与用户预期都按它断言）。
    // 失败项走**统一汇总**（`files-ops.batchFailSummary`，与文件批量重命名同一份实现）：
    // 列出前 3 条「任务 id（原因）」+「另有 N 项」，而不是只给首个原因。
    // 整句模板 + 命名占位符（拼接会在英文模式留下中文碎片，i18n 门禁会红）。
    var msg = tpText('{{label}}：已处理 {{ok}}/{{total}} 个任务', { label: tpText(label), ok: ok, total: total });
    var list = Array.isArray(fails) ? fails : [];
    var sum = (ops.batchFailSummary) ? ops.batchFailSummary(list, 3) : { failed: [], more: 0 };
    if (sum.failed.length) {
      var more = sum.more ? tpText('（另有 {{n}} 项）', { n: sum.more }) : '';
      msg = tpText('{{base}}；失败 {{names}}{{more}}', { base: msg, names: sum.failed.join('、'), more: more });
    }
    if (window.v2toast) {
      window.v2toast(ok === total && !list.length ? 'ok' : 'bad', msg);
    }
    recordOp(list.length ? '{{label}} {{ok}}/{{total}} 个任务 · 失败 {{n}}' : '{{label}} {{ok}}/{{total}} 个任务',
      { label: tpText(label), ok: ok, total: total, n: list.length });
    loadTasks();
  }

  var RECENT_KEY = 'sproxy_v2_task_ops';

  function loadRecentOps() {
    try { return JSON.parse(sessionStorage.getItem(RECENT_KEY) || '[]') || []; } catch (e) { return []; }
  }

  /**
   * recordOp 记录一条「最近操作」。
   *
   * 存**模板 + 参数**而不是成品文案：这样切到英文时整条记录能跟着翻译
   * （此前存拼接好的中文串 ⇒ 英文模式下「最近操作」全是中文，2026-12-13 实测）。
   * 兼容旧记录（纯 `text`）。
   */
  function recordOp(tpl, params) {
    var list = loadRecentOps();
    list.unshift({ ts: Date.now(), tpl: tpl, params: params || {} });
    list = list.slice(0, 5);
    try { sessionStorage.setItem(RECENT_KEY, JSON.stringify(list)); } catch (e) { /* 忽略 */ }
    renderRecentOps();
  }

  function renderRecentOps() {
    var box = el('v2-cs-tasks-recent');
    if (!box) { return; }
    var list = loadRecentOps();
    if (!list.length) { box.hidden = true; return; }
    box.hidden = false;
    var head = tpText('最近操作：');
    box.textContent = head + list.map(function (it) {
      var d = new Date(it.ts);
      // 参数值也要按当前语言翻译：`label` 这类值在记录时是中文（如「批量重试」），
      // 只翻模板不翻参数 ⇒ 英文模式下仍是「Batch retry 1/2 tasks」+「批量重试」（2026-12-13 实测）。
      var params = {};
      Object.keys(it.params || {}).forEach(function (k) { params[k] = tpText(String(it.params[k])); });
      var text = it.tpl ? tpText(it.tpl, params) : (it.text || '');
      return d.toLocaleTimeString() + ' ' + text;
    }).join(' · ');
  }

  function importTasks(file) {
    if (!file) { return; }
    var reader = new FileReader();
    reader.onload = function () {
      var rows = window.v2cloudOps ? window.v2cloudOps.parseTSV(reader.result) : [];
      var targets = rows.filter(function (r) { return r.id || r.url; });
      if (!targets.length) { banner('warn', 'TSV 中没有可导入的 id/url 行'); return; }
      var done = 0;
      var chain = Promise.resolve();
      targets.forEach(function (row) {
        chain = chain.then(function () {
          var payload = row.id ? { task_id: row.id, force: true } : { url: row.url, force: true };
          return api.json('POST', '/api/cloud/tasks/retry', {
            body: new TextEncoder().encode(JSON.stringify(payload)),
            contentType: 'application/json'
          }).then(function () { done += 1; }).catch(function () { /* 单条失败继续 */ });
        });
      });
      chain.then(function () {
        if (window.v2toast) { window.v2toast(done ? 'ok' : 'bad', 'TSV 导入重试 ' + done + '/' + targets.length); }
        recordOp('导入 TSV · 重试 {{ok}}/{{total}}', { ok: done, total: targets.length });
        loadTasks();
      });
    };
    reader.readAsText(file);
  }

  function exportTasks() {
    var list = selectedTaskList();
    if (!list.length) { list = tasks.items; }
    var head = ['id', 'status', 'filename', 'total_size', 'url', 'updated_at'];
    // TSV 没有标准引号机制 ⇒ 必须**替换**分隔符/换行（否则含 TAB 的文件名让整行错列）。
    // 同样走 `shared/csv.js`（含公式注入防护）。
    var tsv = window.sharedCsv;
    if (!tsv) { if (window.v2toast) { window.v2toast('bad', '导出模块未加载（shared/csv.js）'); } return; }
    var lines = [head.map(tsv.tsvCell).join('	')];
    list.forEach(function (t) {
      lines.push([t.id || '', t.status || '', t.filename || '', String(t.total_size || 0), t.url || '',
        t.updated_at || ''].map(tsv.tsvCell).join('	'));
    });
    var nl = String.fromCharCode(10);
    var blob = new Blob([lines.join(nl) + nl], { type: 'text/tab-separated-values' });
    var url = URL.createObjectURL(blob);
    var a = document.createElement('a');
    a.href = url;
    a.download = 'cloud-tasks-' + new Date().toISOString().slice(0, 10) + '.tsv';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(function () { URL.revokeObjectURL(url); }, 2000);
  }

  // 事项 `kind` / `status` 是**协议枚举**：唯一实现（含映射与 i18n）在 v2/issue-labels.js，
  // 未加载时退化为原样显示（不吞值）。
  function issueKindLabel(kind) {
    var L = (typeof window !== 'undefined') ? window.v2issueLabels : null;
    if (L && L.kind) { return L.kind(kind); }
    return kind || '—';
  }

  function issueStatusLabel(status) {
    var L = (typeof window !== 'undefined') ? window.v2issueLabels : null;
    if (L && L.status) { return L.status(status); }
    return status || '—';
  }

  function issueStatusClass(st) {
    if (st === 'resolved') { return 'pill-ok'; }
    if (st === 'ignored') { return 'pill-mute'; }
    return 'pill-warn';
  }

  /**
   * 事项表状态：**服务端分页 + 服务端过滤**（2026-12-05 重做）。
   *
   * 为什么不在前端过滤：`/api/issues` 是"待人工处理"量级但可能上千条；前端过滤只能作用于
   * **已取回的子集**（一旦服务端分页就变成"假筛选"）。因此 q/status 与 offset/limit 一起下发，
   * `total` 由服务端返回（真总数，不受分页影响）。
   */
  var ISSUES_PAGE_SIZE = 50;
  var issues = { items: [], total: 0, offset: 0, q: '', status: '' };

  /** clearIssueFilters 清除事项页的搜索与状态筛选（空态里的「清除筛选」按钮用）。 */
  function clearIssueFilters() {
    issues.q = ''; issues.status = ''; issues.offset = 0;
    var q = el('v2-cs-issues-q'); if (q) { q.value = ''; }
    var st = el('v2-cs-issues-status'); if (st) { st.value = ''; }
    syncIssueHash();
    loadIssues();
  }

  /** issuesPages 总页数（至少 1，便于 UI 显示"第 1 / 1 页"）。 */
  function issuesPages() {
    return Math.max(1, Math.ceil(issues.total / ISSUES_PAGE_SIZE));
  }

  function issuesPageNo() { return Math.floor(issues.offset / ISSUES_PAGE_SIZE) + 1; }

  function renderIssues(items) {
    var tbody = el('v2-cs-issues');
    if (!tbody) { return; }
    // 事项表也参与**行键盘导航**（`j/k`、↑/↓、Home/End、Enter=复制诊断）：
    // 25 行 × 2 个按钮 = 50 次 Tab 才能摸到某一行，键盘用户此前只能这样。
    var iDomK = (typeof window !== 'undefined') ? window.v2dom : null;
    var keepRow = (iDomK && iDomK.captureRowFocus) ? iDomK.captureRowFocus(tbody, 'data-issue-id') : null;
    tbody.textContent = '';
    items.forEach(function (it) {
      var tr = document.createElement('tr');
      if (it.id) { tr.setAttribute('data-issue-id', it.id); }
      // 播报用可读描述（类型中文名 + 路径），不要念一串 uuid。
      tr.setAttribute('data-row-label', issueKindLabel(it.kind) + ' ' + (it.path || ''));
      var kind = document.createElement('td');
      var kp = document.createElement('span');
      kp.className = 'pill pill-bad';
      kp.textContent = issueKindLabel(it.kind);
      kind.appendChild(kp);
      tr.appendChild(kind);

      var vol = document.createElement('td');
      vol.textContent = it.volume || '—';
      tr.appendChild(vol);

      var path = document.createElement('td');
      // `ipath`：窄屏卡片化时**跨整行**（路径是这条事项的主要信息；126px 宽要折 6 行），
      // 并且允许任意断行（外部卷路径常是一个超长无空格 token，不折断就会溢出单元格）。
      // `clip`（既有样式：`overflow-wrap:anywhere` + 子元素 max-width:100%）：
      // 云下载失败事项的路径是**整条 URL**（实测 204 字符无空格），没有它表格会被撑到 2038px
      // ⇒ 整个控制台出现横向滚动条（用户只能左右拖着看「状态/动作」列）。
      // `ipath` 只负责窄屏卡片化时跨整行。
      path.className = 'ipath clip';
      if (it.path) { path.title = it.path; path.setAttribute('data-i18n-skip', ''); }
      var p1 = document.createElement('div'); p1.className = 'mono'; p1.textContent = it.path || '—';
      var p2 = document.createElement('div'); p2.className = 'muted ipath-detail'; p2.style.fontSize = '11px';
      p2.textContent = it.detail || '';
      // 说明最多显示 3 行（CSS 截断）⇒ 完整内容必须能看：悬停 title + 「复制诊断」。
      if (it.detail) { p2.title = it.detail; p2.setAttribute('data-i18n-skip', ''); }
      path.appendChild(p1); path.appendChild(p2);
      tr.appendChild(path);

      var att = document.createElement('td'); att.className = 'r num'; att.textContent = String(it.attempts || 0);
      tr.appendChild(att);

      // 「最近」列：服务端一直返回 `first_seen` / `last_seen` / `next_retry_at` / `resolved_at`，
      // 但 UI 只显示 `last_seen` ⇒ 三个关键问题都答不了：
      //   · 这问题**存在多久了**（first_seen）—— 新冒出的和拖了一个月的不该同等对待；
      //   · **下一次自动重试是什么时候**（next_retry_at）—— 用户不知道该等还是该手动处理；
      //   · 已解决的**什么时候解决的**（resolved_at）。
      // 把三者收进同一列的 title（不占横向空间，hover 可见），并把「存在时长」直接显示。
      var last = document.createElement('td'); last.className = 'num muted';
      var lastSeenTS = it.last_seen ? Date.parse(it.last_seen) : NaN;
      var firstSeenTS = it.first_seen ? Date.parse(it.first_seen) : NaN;
      var nextRetryTS = it.next_retry_at ? Date.parse(it.next_retry_at) : NaN;
      var resolvedTS = it.resolved_at ? Date.parse(it.resolved_at) : NaN;
      last.textContent = isNaN(lastSeenTS) ? '—' : fmt.formatTime(lastSeenTS);
      var tips = [];
      if (!isNaN(firstSeenTS)) {
        tips.push('首次发现：' + fmt.formatTime(firstSeenTS));
        var ageMin = Math.floor((Date.now() - firstSeenTS) / 60000);
        if (ageMin >= 0) {
          tips.push('已存在 ' + fmt.formatDuration(ageMin * 60000));
        }
      }
      if (!isNaN(nextRetryTS)) {
        tips.push('下次自动重试：' + fmt.formatTime(nextRetryTS));
      } else if (it.retryable === false) {
        tips.push('不会自动重试（需人工处理）');
      }
      if (!isNaN(resolvedTS)) {
        tips.push('解决于：' + fmt.formatTime(resolvedTS));
      }
      if (it.resolution) {
        tips.push('处置说明：' + it.resolution);
      }
      if (tips.length) { last.title = tips.join(String.fromCharCode(10)); }
      tr.appendChild(last);

      var st = document.createElement('td');
      var sp = document.createElement('span');
      sp.className = 'pill ' + issueStatusClass(it.status);
      sp.textContent = issueStatusLabel(it.status);
      st.appendChild(sp);
      tr.appendChild(st);

      var act = document.createElement('td');
      act.className = 'r actions';
      // **动作清单由纯函数决定**（issue-actions.js）：服务端判据优先
      // （retryable=false 不给重试）、无 task id 不给打包/预览（点了必然报错）、
      // 已解决/已忽略不给任何动作。此处只负责把 id 映射到 handler。
      var IA = window.v2issueActions;
      var actions = IA ? IA.actionsFor(it) : [];
      actions.forEach(function (a) {
        var btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'btn btn-sm ' + (a.danger ? 'btn-ghost' : '');
        btn.textContent = a.label;
        btn.title = a.hint || '';
        btn.setAttribute('data-issue-action', a.id);
        btn.addEventListener('click', function () {
          if (a.id === 'retry') { retryCloudIssue(it); return; }
          if (a.id === 'archive') { archiveCloudIssue(it); return; }
          if (a.id === 'preview') { previewCloudIssue(it); return; }
          if (a.id === 'copy-diagnostic') {
            var txt = IA ? IA.diagnosticText(it) : '';
            copyText(txt, '已复制诊断信息');
            return;
          }
          if (a.id === 'resolve') { askResolve(it, act); }
        });
        act.appendChild(btn);
      });
      tr.appendChild(act);
      tbody.appendChild(tr);
    });
    var empty = el('v2-cs-issues-empty');
    if (empty) {
      // 同任务表：筛选后无结果不能显示「暂无待处理事项」。
      var iDom = (typeof window !== 'undefined') ? window.v2dom : null;
      var iHint = (iDom && iDom.emptyFilterHint)
        ? iDom.emptyFilterHint('待处理事项', { query: issues.q, filtered: !!issues.status, onClear: clearIssueFilters })
        : null;
      if (iHint && iDom) { iDom.applyEmptyHint(empty, iHint); }
      empty.hidden = items.length > 0;
    }
    // 行内「解决/忽略」会让表格重渲染 ⇒ 渲染完把焦点放回列表（否则落回 body，键盘用户要重新 Tab）。
    var rDom = (typeof window !== 'undefined') ? window.v2dom : null;
    if (rDom && rDom.applyRefocus) { rDom.applyRefocus(); }
    if (rDom && rDom.restoreRowFocus) { rDom.restoreRowFocus(tbody, 'data-issue-id', keepRow); }
  }

  function issueBtn(text, handler) {
    var b = document.createElement('button');
    b.type = 'button'; b.className = 'btn btn-sm btn-ghost'; b.textContent = text;
    b.addEventListener('click', handler);
    return b;
  }

  /** 从事项 detail 里取 task=<id>（服务端登记格式：`task=xxx 类别=…`）。 */
  /** 复制：唯一实现在 v2/copy.js（含「不支持 / 被拒」分支，此前三处各写一份）。 */
  function copyText(text, okMsg) {
    if (window.v2copy) { window.v2copy.text(text, { okMsg: okMsg }); return; }
    if (window.v2toast) { window.v2toast('warn', '剪贴板不可用'); }
  }

  function issueTaskID(it) {
    var m = /task=([^\s；]+)/.exec(String(it.detail || ''));
    return m ? m[1] : '';
  }

  /** 重试下载：按转存目标（volume+path）或 URL 触发，与 CLI 同一内核。 */
  function retryCloudIssue(it) {
    var payload;
    if (it.volume && it.volume !== 'cloud' && it.path) {
      payload = { transfer_volume: it.volume, transfer_path: it.path, force: true };
    } else if (it.path) {
      payload = { url: it.path, force: true };
    } else {
      if (window.v2toast) { window.v2toast('warn', '该事项缺少可重试的来源'); }
      return;
    }
    api.json('POST', '/api/cloud/tasks/retry', {
      body: new TextEncoder().encode(JSON.stringify(payload)), contentType: 'application/json'
    }).then(function () {
      if (window.v2toast) { window.v2toast('ok', '已提交重试'); }
      loadIssues();
    }).catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '重试'), errTech(e)); } });
  }

  /** 打包已完成：对该任务所在组归档（不带 require_all，允许部分交付）；无组则对单任务归档。 */
  function archiveCloudIssue(it) {
    var taskID = issueTaskID(it);
    if (!taskID) { if (window.v2toast) { window.v2toast('warn', '事项未记录任务 ID，无法打包'); } return; }
    api.json('GET', '/api/cloud/tasks/' + encodeURIComponent(taskID))
      .then(function (task) {
        var gid = (task && task.group_id) || '';
        if (gid) {
          return api.json('POST', '/api/cloud/groups/' + encodeURIComponent(gid) + '/archive', {
            body: new TextEncoder().encode(JSON.stringify({})), contentType: 'application/json'
          });
        }
        // 无组：回落单任务归档（服务端已有 /tasks/{id}/archive）。
        return api.json('POST', '/api/cloud/tasks/' + encodeURIComponent(taskID) + '/archive', {
          body: new TextEncoder().encode(JSON.stringify({})), contentType: 'application/json'
        });
      })
      .then(function (res) {
        if (window.v2toast) { window.v2toast('ok', '已打包 ' + ((res && res.file) || '')); }
      })
      .catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '打包'), errTech(e)); } });
  }

  /** 预览已完成：任务 completed 时直接打开预览浮层（cloud 桶文件，kind=cloud_task）。 */
  function previewCloudIssue(it) {
    var taskID = issueTaskID(it);
    if (!taskID) { if (window.v2toast) { window.v2toast('warn', '事项未记录任务 ID，无法预览'); } return; }
    api.json('GET', '/api/cloud/tasks/' + encodeURIComponent(taskID))
      .then(function (task) {
        if (!task || task.status !== 'completed') { throw new Error('任务尚未完成，暂无可预览文件'); }
        if (!window.v2preview || !window.v2preview.openCloudTask) { throw new Error('预览模块不可用'); }
        window.v2preview.openCloudTask(task.id, task.filename);
      })
      .catch(function (e) { if (window.v2toast) { window.v2toast('warn', e.message || String(e)); } });
  }

  /**
   * exportIssues 导出**当前筛选下的全部**匹配项（不是当前页）。
   *
   * 2026-12-05：分页上移到服务端后，导出必须自己再取一次全量（`limit=0` ⇒ 全部），
   * 否则只会导出当前页 50 条 —— 而提示文案承诺的是「导出 CSV 含全部」。
   */
  function exportIssues() {
    var qs = '/api/issues?limit=0' +
      (issues.status ? ('&status=' + encodeURIComponent(issues.status)) : '') +
      (issues.q ? ('&q=' + encodeURIComponent(issues.q)) : '');
    api.json('GET', qs).then(function (body) {
      var list = (body && body.items) || [];
      if (!list.length) { if (window.v2toast) { window.v2toast('warn', '没有可导出的条目'); } return; }
      writeIssuesCSV(list);
    }).catch(function (e) {
      if (window.v2toast) { window.v2toast('bad', errText(e, '导出'), errTech(e)); }
    });
  }

  function writeIssuesCSV(list) {
    // 列要够用（导出是给 Excel/工单排障的）：补 first_seen / next_retry_at / retryable /
    // last_error / resolution —— 此前只有 last_seen 与 detail，判断「存在多久、还会不会自动重试、
    // 已解决时填了什么说明」都得回页面逐条 hover。
    var head = ['id', 'kind', 'volume', 'path', 'status', 'retryable', 'attempts', 'occurrences',
      'first_seen', 'last_seen', 'next_retry_at', 'resolved_at', 'resolution', 'last_error', 'detail'];
    // 转义走 `shared/csv.js`（唯一实现）：既处理引号/分隔符，又**防公式注入**
    // （文件路径来自用户，`=cmd|...` 这类名字导出后用 Excel 打开会执行）。
    var csv = window.sharedCsv;
    if (!csv) { if (window.v2toast) { window.v2toast('bad', '导出模块未加载（shared/csv.js）'); } return; }
    var rows = [csv.row(head)];
    list.forEach(function (it) {
      rows.push(csv.row([it.id, it.kind, it.volume, it.path, it.status,
        it.retryable === false ? 'false' : 'true', it.attempts, it.occurrences,
        it.first_seen, it.last_seen, it.next_retry_at, it.resolved_at, it.resolution, it.last_error, it.detail]));
    });
    var blob = new Blob([rows.join(String.fromCharCode(10)) + String.fromCharCode(10)], { type: 'text/csv' });
    var url = URL.createObjectURL(blob);
    var a = document.createElement('a');
    a.href = url;
    a.download = 'issues-' + new Date().toISOString().slice(0, 10) + '.csv';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(function () { URL.revokeObjectURL(url); }, 2000);
  }

  function askResolve(it, cell) {
    cell.textContent = '';
    var input = document.createElement('input');
    input.type = 'text';
    input.placeholder = '处置说明（必填）';
    // placeholder 不是 label（输入后即消失、部分读屏不读）⇒ 补可访问名称。
    input.setAttribute('aria-label', '处置说明');
    input.style.cssText = 'height:26px;padding:0 6px;border:1px solid var(--border-strong);border-radius:6px;background:var(--surface);color:var(--text);font-size:12px;width:150px';
    var ok = document.createElement('button');
    ok.type = 'button'; ok.className = 'btn btn-sm'; ok.textContent = '确认';
    var cancel = document.createElement('button');
    cancel.type = 'button'; cancel.className = 'btn btn-sm btn-ghost'; cancel.textContent = '取消';
    cancel.addEventListener('click', function () { loadIssues(); });
    ok.addEventListener('click', inflightGuard(ok, function () {
      var note = input.value.trim();
      if (!note) { if (window.v2toast) { window.v2toast('warn', '请填写处置说明'); } return; }
      // 登记「重渲染后焦点回事项表」（动作会整体重渲染）。
      var rDom = (typeof window !== 'undefined') ? window.v2dom : null;
      if (rDom && rDom.markRefocus) { rDom.markRefocus('#v2-cs-issues'); }
      return api.json('POST', '/api/issues/resolve?id=' + encodeURIComponent(it.id) + '&note=' + encodeURIComponent(note), {})
        .then(function () { if (window.v2toast) { window.v2toast('ok', '已标记解决'); } loadIssues(); })
        .catch(function (e) { if (window.v2toast) { window.v2toast('bad', errText(e, '操作'), errTech(e)); } });
    }));
    cell.appendChild(input); cell.appendChild(ok); cell.appendChild(cancel);
    input.focus();
  }

  function loadIssues() {
    var tbody = el('v2-cs-issues');
    if (!tbody) { return; }
    var iDomL = (typeof window !== 'undefined') ? window.v2dom : null;
    if (iDomL && iDomL.loadingState) { iDomL.loadingState(tbody, 'v2-cs-issues-empty', 7); }
    var tok = latestToken('console:issues');
    // 服务端分页 + 服务端过滤（`q`/`status` 与 `offset`/`limit` 一起下发）：
    // 前端过滤只作用于已取回子集 = 假筛选，因此过滤必须在与分页同一侧。
    var qs = '/api/issues?limit=' + ISSUES_PAGE_SIZE +
      (issues.offset > 0 ? ('&offset=' + issues.offset) : '') +
      (issues.status ? ('&status=' + encodeURIComponent(issues.status)) : '') +
      (issues.q ? ('&q=' + encodeURIComponent(issues.q)) : '');
    return api.json('GET', qs)
      .then(function (body) {
      if (tok.stale()) { return; }
        issues.items = (body && body.items) || [];
        issues.total = (body && typeof body.total === 'number') ? body.total : issues.items.length;
        // 越界（数据变少后停在末页）⇒ 回到最后一页重取一次。
        if (!issues.items.length && issues.offset > 0 && issues.total > 0) {
          issues.offset = Math.max(0, (issuesPages() - 1) * ISSUES_PAGE_SIZE);
          return loadIssues();
        }
        renderIssues(issues.items);
        renderIssuesPaging();
        overviewState.issues = issues.total;
        renderNextSteps();
      })
      .catch(function (e) {
      banner('warn', errText(e, '待处理事项加载'), errTech(e),
        { boxId: 'v2-cs-issues-state', retry: function () { loadIssues(); } });
    });
  }

  /** renderIssuesPaging 渲染「第 X / Y 页 · 共 N 项」与上/下页可用性。 */
  function renderIssuesPaging() {
    var label = el('v2-cs-issues-page');
    var prev = el('v2-cs-issues-prev');
    var next = el('v2-cs-issues-next');
    var pages = issuesPages();
    var page = issuesPageNo();
    if (label) {
      // 用 i18n 的**数字模板**（整句查表，词典里是 `第 # / # 页 · 共 # 项`，
      // `tp()` 会把 `#` 按顺序换成实际数字）。逐段拼接既进不了词典也无法翻译（中英语序不同）。
      // 文案归 i18n 所有（`pagingText`）：多段 + 多数字的句子在视图里拼会产生
      // 无法翻译的碎片字面量（中英语序不同）。视图只传数字。
      label.textContent = (window.v2i18n && window.v2i18n.pagingText)
        ? window.v2i18n.pagingText(page, pages, issues.total)
        : '';
    }
    // 与任务分页同口径：禁用箭头必须说明原因。
    var PI = (typeof window !== 'undefined') ? window.v2i18n : null;
    var tipI = function (tpl) { return (PI && PI.tp) ? PI.tp(tpl, {}) : tpl; };
    if (prev) {
      prev.disabled = issues.offset <= 0;
      if (prev.disabled) { prev.setAttribute('title', tipI('已在第一页')); }
      else { prev.removeAttribute('title'); }
    }
    if (next) {
      next.disabled = issues.offset + ISSUES_PAGE_SIZE >= issues.total;
      if (next.disabled) { next.setAttribute('title', tipI('已是最后一页')); }
      else { next.removeAttribute('title'); }
    }
  }

  /** 近 1 小时云任务失败数（真实 /api/cloud/tasks?status=failed，按 updated_at 过滤）。 */
  /**
   * renderNextSteps 渲染「下一步」建议（至多 3 条，全部可点击导航）。
   *
   * 数据来自概览已拿到的统计 + 卷数 + 失败任务数 + 事项数（不额外请求，
   * 避免为了"建议"多打 4 个接口）。任一项拿不到就按 0 处理（纯函数侧已归一）。
   */
  function renderNextSteps() {
    var box = el('v2-cs-next');
    if (!box) { return; }
    var mod = window.v2next;
    if (!mod) { return; }
    box.textContent = '';
    var steps = mod.nextSteps({
      volumes: overviewState.volumes,
      files: overviewState.files,
      failedTasks: overviewState.failedTasks,
      issues: overviewState.issues,
      shares: overviewState.shares,
      trash: overviewState.trash
    }, 3);
    steps.forEach(function (s) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'btn next-step';
      b.setAttribute('data-next', s.kind);
      var strong = document.createElement('b');
      strong.textContent = s.label;
      var hint = document.createElement('span');
      hint.className = 'muted';
      hint.textContent = s.hint;
      b.appendChild(strong);
      b.appendChild(hint);
      b.addEventListener('click', function () {
        if (s.target) { location.hash = s.target; }
      });
      box.appendChild(b);
    });
    var card = el('v2-cs-next-card');
    if (card) { card.hidden = steps.length === 0; }
  }

  /** overviewState 汇集概览各处数据（供「下一步」与 KPI 联动；缺项一律 0）。 */
  var overviewState = { volumes: 0, files: 0, failedTasks: 0, issues: 0, shares: 0, trash: 0 };

  function loadTrend() {
    var box = el('v2-cs-trend');
    if (!box) { return; }
    var v = box.querySelector('.v');
    // **服务端**按 UpdatedAt 过滤 + 用 `total` 计数（2026-12-06）：
    // 此前取 `limit=200` 再在前端按时间筛 ⇒ 失败任务超过 200 条时这个 KPI 会**少算**，
    // 而它正是"要不要立刻处理"的判据。过滤下推 + 只读 total，前端不再数数。
    var since = Math.floor((Date.now() - 3600 * 1000) / 1000);
    api.json('GET', '/api/cloud/tasks?status=failed&since=' + since + '&limit=1')
      .then(function (body) {
        var n = (body && typeof body.total === 'number') ? body.total : 0;
        if (v) { v.textContent = String(n); }
        overviewState.failedTasks = n;
        renderNextSteps();
      })
      .catch(function () { if (v) { v.textContent = '—'; } });
  }

  function load() {
    banner('', '');
    var tok = latestToken('console:overview');
    api.json('GET', '/api/stats')
      .then(function (s) {
      if (tok.stale()) { return; } renderStats(s); loadTrend(); })
      .catch(function (e) {
        if (String(e.message || '').indexOf('尚未完成') !== -1 || String(e.message || '').indexOf('503') !== -1) {
          banner('warn', '存储统计尚未完成首次扫描，稍后刷新。', '', { retry: function () { load(); } });
        } else {
          banner('warn', errText(e, '统计加载'), errTech(e), { retry: function () { load(); } });
        }
      });

    // 卷列表 + 「装配失败的用户卷」：后者**不在** /api/volumes 里（没有运行时实例），
    // 只列前者会让运维以为「卷不存在」，而实际是配置冲突/后端构造失败（2026-12-05 生产实测：
    // vault 与 baidu 争 mydisk:s，控制台完全看不到）。两路请求并行；用户卷请求失败不影响主列表。
    // 加载态：表格初始为空 + 空态隐藏 ⇒ 加载完成前是**纯空白**，用户会以为「没有卷」。
    // 先放一行「加载中…」（与 `v2-cs-storage` 的文案同口径），成功/失败后再替换。
    showTableLoading('v2-cs-volumes', 5);
    Promise.all([
      api.json('GET', '/api/volumes'),
      api.json('GET', '/api/volumes/user').catch(function () { return null; }),
    ])
      .then(function (res) { renderVolumes(res[0], res[1]); })
      .catch(function (e) {
        clearTableBody('v2-cs-volumes'); // 失败：清掉加载行（让横幅说明原因，不留半截表）
        banner('warn', errText(e, '卷加载'), errTech(e), { retry: function () { load(); } });
      });

    api.json('GET', '/api/audit?limit=8')
      .then(function (body) { renderAudit(body); })
      .catch(function () { var card = el('v2-cs-audit-card'); if (card) { card.hidden = true; } });
  }

  function init() {
    var refresh = el('v2-cs-refresh');
    if (refresh) { refresh.addEventListener('click', load); }
    window.addEventListener('hashchange', function () {
      var h = parseConsoleHash();
      if (!h) { return; }
      if (h.redirect) {
        // 改写到正确的域：用 location.hash 而不是 replaceState —— 顶层 panel 由 shell 的
        // hashchange 渲染，replaceState 不触发事件会把「系统」页留在隐藏状态。
        // 用 replace 语义（`location.replace`）避免历史里留下错地址。
        try { window.location.replace('#/' + h.redirect + queryOf(h.params)); } catch (e) { window.location.hash = '#/' + h.redirect; }
        return;
      }
      setPane(h.section, h.params, true);
    });
    // 切语言要重算面包屑：它取的是**导航/左栏的渲染文本**，那两者会被 i18n 改写，
    // 面包屑若只在 setPane 时算一次，切到英文后会停留在中文（实测 2026-12-10）。
    window.addEventListener('v2:lang', function () {
      // 打开着的任务详情要重渲染：阶段名/字段标签是渲染期取语言的。
      // 「最近操作」是模板产出的动态文本（`applyTexts` 扫不到整句）⇒ 切语言后必须重渲染。
      renderRecentOps();
      var dt = el('v2-cs-tasks-detail');
      if (dt && !dt.hidden && lastDetailResp) {
        renderTaskDetail(lastDetailResp);
        // 重渲染产出的是**源码语言**文案（标签/枚举的中文键）⇒ 必须再跑一次 i18n 管线，
        // 否则刚翻好的英文又被覆盖回中文（实测：re-render 后 8 个字段标签变回中文）。
        var I = (typeof window !== 'undefined') ? window.v2i18n : null;
        if (I && I.apply) { I.apply(); }
        if (I && I.applyAttrs) { I.applyAttrs(); }
      }
      // 副标题是从 DOM（导航/左栏）取的名字 ⇒ 语言切换后必须重算。
      // 但必须**按当前路由**判断：离开控制台后 domainName 仍是旧值（它只在 setPane 里更新）
      // ⇒ 若不看 hash 就会在文件页上把副标题写成「控制台 / 分享链接」（实测）。
      var h = (window.location.hash || '');
      if (h.indexOf('#/console') === 0) { setPaneSubtitle('console', pane); }
      else if (h.indexOf('#/system') === 0) { setPaneSubtitle('system', pane); }
    });
    Array.prototype.forEach.call(document.querySelectorAll('.rail [data-cs]'), function (b) {
      b.addEventListener('click', function () {
        if (b.disabled) { return; }
        var name = b.getAttribute('data-cs');
        // 改 hash 而不是直接 setPane：跨域时 shell.renderRoute 要切顶层 panel（system / console）。
        try { window.location.hash = paneHash(name); } catch (e) { setPane(name); }
      });
    });
    var tr = el('v2-cs-tasks-refresh'); if (tr) { tr.addEventListener('click', loadTasks); }
    var tq = el('v2-cs-tasks-q');
    if (tq) {
      // 输入 250ms 无变化才请求：逐键请求会打满服务端并让结果闪烁（本地渲染仍即时）。
      var qTimer = null;
      // Esc：有内容 ⇒ 清空并立即重取；已空 ⇒ 退出输入框（与文件页搜索同一口径）。
      tq.addEventListener('keydown', function (e) {
        if (e.key !== 'Escape') { return; }
        e.preventDefault();
        e.stopPropagation();
        if (!tq.value) { tq.blur(); return; }
        tq.value = '';
        tasks.q = '';
        tasks.page = 1;
        pendingFilterAnnounce = true;
        renderTaskRows(); syncTaskHash(); loadTasks(); resetTaskScroll();
      });
      tq.addEventListener('input', function () {
        tasks.q = tq.value.trim();
        tasks.page = 1;
        renderTaskRows();   // 先就地重渲染（已加载子集上的即时反馈）
        syncTaskHash();
        if (qTimer) { clearTimeout(qTimer); }
        qTimer = setTimeout(function () {
          qTimer = null;
          loadTasks();      // 再拉服务端的全量搜索结果
        }, 250);
      });
    }
    // 过滤/排序变更 ⇒ **回到第一页并重新向服务端取数**（服务端过滤+分页后，纯重渲染没有意义）。
    // 同时**显式清空选择**：筛选变了还留着看不见的勾选，用户会以为批量动作只作用于眼前几条。
    var reload = function () {
      if (selectedIds().length && window.v2toast) {
        window.v2toast('warn', '筛选已变更，已清空所选');
      }
      tasks.selected = Object.create(null);
      // 置标志：新数据回来后在 renderPager 里播报「筛选已应用：第 X / Y 页 · 共 N 项」。
      pendingFilterAnnounce = true;
      renderTaskRows(); syncTaskHash(); loadTasks(); resetTaskScroll();
    };
    var ts = el('v2-cs-tasks-status');
    if (ts) { ts.addEventListener('change', function () { tasks.status = ts.value; tasks.page = 1; reload(); }); }
    var szSel = el('v2-cs-tasks-size');
    if (szSel) { szSel.addEventListener('change', function () { tasks.size = szSel.value; tasks.page = 1; reload(); }); }
    var so = el('v2-cs-tasks-sort');
    if (so) { so.addEventListener('change', function () { tasks.sort = so.value; tasks.page = 1; reload(); }); }
    var od = el('v2-cs-tasks-order');
    if (od) { od.addEventListener('change', function () { tasks.order = od.value; tasks.page = 1; reload(); }); }
    // 翻页**不清空选择**（跨页保留是明确的产品语义）：只换页 + 重新取数。
    var goPage = function (p) {
      tasks.page = Math.max(1, p);
      renderTaskRows(); syncTaskHash(); loadTasks(); resetTaskScroll();
    };
    var prev = el('v2-cs-tasks-prev');
    if (prev) { prev.addEventListener('click', function () { goPage(tasks.page - 1); }); }
    var next = el('v2-cs-tasks-next');
    if (next) { next.addEventListener('click', function () { goPage(tasks.page + 1); }); }
    var bSelClear = el('v2-cs-tasks-sel-clear');
    if (bSelClear) {
      bSelClear.addEventListener('click', function () {
        tasks.selected = Object.create(null);
        renderTaskRows();
      });
    }
    // 表头全选：只作用于**当前页已加载**的任务（跨页选择仍靠逐页勾——分页下"全选"必须说明范围）。
    var bAll = el('v2-cs-tasks-all');
    if (bAll) {
      bAll.addEventListener('change', function () {
        var list = tasks.items || [];
        tasks.selected = tasks.selected || Object.create(null);
        list.forEach(function (t) {
          if (bAll.checked) { tasks.selected[t.id] = t.status; } else { delete tasks.selected[t.id]; }
        });
        renderTaskRows();
        // 渲染只重画表格；批量按钮的可用性要跟着重算（否则「全选后按钮仍是灰的」——
        // 实测：失败/已取消都在选中集合里，批量重试却仍 disabled 并提示「没有失败/已取消」）。
        syncTaskActions();
        var d = (typeof window !== 'undefined') ? window.v2dom : null;
        var I = (typeof window !== 'undefined') ? window.v2i18n : null;
        // 整句模板 + 命名占位符（不拼接），否则碎片无法翻译。
        var tpl = bAll.checked ? '已全选当前页 {{n}} 个任务' : '已取消选择当前页任务';
        var msg = (I && I.tp) ? I.tp(tpl, { n: list.length }) : tpl;
        if (d && d.announce) { d.announce(msg); }
      });
    }
    // 批量动作是**多次写请求**（按动作分组逐批发出）：连点会跑两遍 —— 第二批面对的已是「已取消/已重试」
    // 的任务，逐项报错被当成「假失败」（第一次其实成功了）。按钮在途期间禁用并显示处理中文案。
    var bRetry = el('v2-cs-tasks-retry');
    if (bRetry) {
      bRetry.addEventListener('click', inflightGuard(bRetry, function () {
        return batchTasks('retry');
      }, { label: '重试中…' }));
    }
    var bCancel = el('v2-cs-tasks-cancel');
    if (bCancel) {
      bCancel.addEventListener('click', inflightGuard(bCancel, function () {
        return batchTasks('cancel');
      }, { label: '取消中…' }));
    }
    var bExport = el('v2-cs-tasks-export'); if (bExport) { bExport.addEventListener('click', exportTasks); }
    var imp = el('v2-cs-tasks-import');
    if (imp) { imp.addEventListener('change', function () { importTasks(imp.files && imp.files[0]); imp.value = ''; }); }
    // 触发器是真按钮（file input 是 hidden）：与上传按钮同一修法。
    var impOpen = el('v2-cs-tasks-import-open');
    if (impOpen && imp) { impOpen.addEventListener('click', function () { imp.click(); }); }
    renderRecentOps();
    var ir = el('v2-cs-issues-refresh'); if (ir) { ir.addEventListener('click', loadIssues); }
    var iq = el('v2-cs-issues-q');
    if (iq) {
      // 搜索走**服务端**（前端过滤只作用于已取回子集 = 假筛选）；250ms 防抖避免逐键请求。
      var iTimer = null;
      iq.addEventListener('input', function () {
        issues.q = iq.value.trim();
        issues.offset = 0;
        syncIssueHash();
        if (iTimer) { clearTimeout(iTimer); }
        iTimer = setTimeout(function () { iTimer = null; loadIssues(); }, 250);
      });
    }
    var ist = el('v2-cs-issues-status');
    if (ist) {
      ist.addEventListener('change', function () {
        issues.status = ist.value;
        issues.offset = 0;   // 过滤变了 ⇒ 回到第一页（否则可能停在越界页）
        syncIssueHash();
        loadIssues();
      });
    }
    var iprev = el('v2-cs-issues-prev');
    if (iprev) {
      iprev.addEventListener('click', function () {
        issues.offset = Math.max(0, issues.offset - ISSUES_PAGE_SIZE);
        loadIssues();
      });
    }
    var inext = el('v2-cs-issues-next');
    if (inext) {
      inext.addEventListener('click', function () {
        if (issues.offset + ISSUES_PAGE_SIZE >= issues.total) { return; }
        issues.offset += ISSUES_PAGE_SIZE;
        loadIssues();
      });
    }
    var iex = el('v2-cs-issues-export'); if (iex) { iex.addEventListener('click', exportIssues); }
    var iscan = el('v2-cs-issues-scan');
    if (iscan) {
      var triggerScan = function () {
        iscan.disabled = true;
        // 忙碌要**看得见**：全量存储审查可能跑几十秒，只变灰的话用户以为没反应（会再点）。
        var prevLabel = iscan.textContent;
        iscan.textContent = '扫描中…';
        iscan.setAttribute('aria-busy', 'true');
        api.json('POST', '/api/issues/scan', {})
          .then(function (res) {
            var msg = '已触发存储审查' + (res && res.reported != null ? '（登记 ' + res.reported + ' 项）' : '');
            if (window.v2toast) { window.v2toast('ok', msg); }
            // 读屏：结果不能只靠 toast（视觉浮层）。
            var d = (typeof window !== 'undefined') ? window.v2dom : null;
            if (d && d.announce) { d.announce(msg); }
            loadIssues();
          })
          .catch(function (e) {
            // 操作失败也带「重试」：用户不必再找一次按钮。
            banner('warn', errText(e, '扫描'), errTech(e), { retry: triggerScan });
          })
          .then(function () {
            iscan.disabled = false;
            iscan.textContent = prevLabel;
            iscan.removeAttribute('aria-busy');
          });
      };
      iscan.addEventListener('click', triggerScan);
    }
    var h = parseConsoleHash();
    if (h && h.redirect) {
      try { window.location.replace('#/' + h.redirect + queryOf(h.params)); } catch (e) { window.location.hash = '#/' + h.redirect; }
      return;
    }
    if (h) { setPane(h.section, h.params, true); }
    else if (isActive()) { load(); }
  }

  // 传输页通过这两个入口驱动任务表（唯一实现仍在本文件；页面只触发，不自己取数）。
  if (typeof window !== 'undefined') {
    window.v2console = {
      loadTasks: function () {
        try { return loadTasks(); } catch (e) { return undefined; }
      },
      setTaskStatus: function (status) {
        tasks.status = status || '';
        tasks.page = 1;
        renderTaskRows(); syncTaskHash(); loadTasks(); resetTaskScroll();
      }
    };
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
