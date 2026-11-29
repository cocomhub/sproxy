// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache-pools.js —— 「远程卷本地缓存」Web UI 纯函数 + 缓存池管理页装配。
//
// 数据源（服务端任务 17 的运维面，docs/api.md）：
//   GET  /api/cache/pools                 池/盘用量、条目数、local_only 积压
//   GET  /api/cache/volumes/{name}        单卷按状态分桶的条目/字节 + local_only 原因
//   POST /api/cache/purge                 按卷清空（默认拒绝丢弃 local_only，force=true 才丢）
//   PUT  /api/volumes/{name}/settings/cache  卷级开关（复用通用卷设置分区）
//
// 设计约定（与 web/static 根下既有纯函数模块一致）：
//   - 本文件是 classic script（无 import/export）：浏览器挂全局 `cachePools`，Node 侧同时写入
//     `globalThis.cachePools` 并经 `module.exports` 供 `node --test`（测试用 ESM 命名导入）。
//     消费脚本只读全局 `cachePools` 即可——**不要**再各自写 `typeof cachePools/require(...)`
//     的解析胶水（本文件是唯一发布点）。
//   - 文本格式化/归一化全部是纯函数（无 DOM、无网络），DOM 装配集中在 init/load/render。
//   - 中文文案；命中率只在服务端给出 hits/misses 时渲染，**不伪造**（当前 HTTP 面未暴露，
//     百分比恒来自 /metrics；UI 显示「—」并指向 /metrics）。
//   - `formatCacheBytes`（二进制 KiB 档）与旧模块的 `formatSize`（十进制 GB 档）**用途不同、
//     不可混用**：前者用于缓存池/条目等运维数值（与 /metrics 的字节口径一致），后者用于卷容量
//     等旧页面展示；同一页面内混用会出现「1 GiB」与「1.07 GB」并存。新增缓存相关展示一律用本文件。

'use strict';

(function () {
  'use strict';

  function num(v) {
    var n = Number(v);
    return isFinite(n) && n > 0 ? n : 0;
  }

  /** 字节 → 人类可读（**二进制 KiB 档**，>=1 KiB 保留 1 位小数；非法/负数 → "0 B"）。
   *  与旧模块的 `formatSize`（十进制 GB 档）用途不同、不可混用，见文件头注释。 */
  function formatCacheBytes(n) {
    var v = Number(n);
    if (!isFinite(v) || v <= 0) { return '0 B'; }
    var units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
    var i = 0;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i += 1; }
    return (i === 0 ? String(Math.round(v)) : v.toFixed(1)) + ' ' + units[i];
  }

  /** 命中率文案；无样本（hits+misses <= 0）→ "—"。 */
  function formatCacheHitRate(hits, misses) {
    var total = num(hits) + num(misses);
    if (total <= 0) { return '—'; }
    return (num(hits) / total * 100).toFixed(1) + '%';
  }

  /**
   * 用量文案：`1.0 KiB / 4.0 KiB · 50.0%`（max <= 0 → 上限显示「不限」；无命中样本 → 不追加
   * 百分比）。bytes 与命中率是两个正交维度，缺任一都不臆造。
   */
  function formatCacheUsage(o) {
    var u = o || {};
    var used = num(u.used);
    var max = num(u.max);
    var text = formatCacheBytes(used) + ' / ' + (max > 0 ? formatCacheBytes(max) : '不限');
    var total = num(u.hits) + num(u.misses);
    if (total > 0) { text += ' · ' + formatCacheHitRate(u.hits, u.misses); }
    return text;
  }

  /** 池用量百分比（容量 0/缺省 = 不限 → null；截顶 100）。 */
  function poolUsagePct(pool) {
    var p = pool || {};
    var cap = num(p.capacity);
    if (cap <= 0) { return null; }
    return Math.min(100, Math.round(num(p.used) / cap * 100));
  }

  function normalizeStorage(s) {
    return {
      index: num(s.index),
      root: String(s.root == null ? '' : s.root),
      used: num(s.used),
      maxBytes: num(s.max_bytes),
      available: num(s.available),
      availableKnown: !!s.available_known,
      unavailable: !!s.unavailable,
    };
  }

  /** GET /api/cache/pools 响应 → 前端视图（snake_case 归一 + 丢弃空项）。 */
  function normalizePools(body) {
    var list = body && Array.isArray(body.pools) ? body.pools : [];
    return list.filter(Boolean).map(function (p) {
      var storages = Array.isArray(p.storages) ? p.storages : [];
      return {
        name: String(p.name == null ? '' : p.name),
        used: num(p.used),
        capacity: num(p.capacity),
        entries: num(p.entries),
        localOnly: num(p.local_only),
        storages: storages.filter(Boolean).map(normalizeStorage),
      };
    });
  }

  /** 单盘用量文案：`#0 · 3.0 KiB / 4.0 KiB · /cache/a`（不可用显式标注）。 */
  function formatStorageText(s) {
    var st = s || {};
    var cap = num(st.maxBytes);
    var text = '#' + num(st.index) + ' · ' + formatCacheBytes(num(st.used)) + ' / ' +
      (cap > 0 ? formatCacheBytes(cap) : '不限');
    if (st.root) { text += ' · ' + String(st.root); }
    if (st.unavailable) { text += '（不可用）'; }
    return text;
  }

  /**
   * parseRemoteCacheCounters 从 `/metrics` 文本解析 `sproxy_remote_cache_{hits,misses}_total`。
   *
   * 为什么走 /metrics 而不是 HTTP API：命中/未命中是**进程级累计计数**（指标渲染时全池聚合，
   * 无 pool/volume 标签），`GET /api/cache/pools` 只有瞬时用量。因此命中率只能在池管理页
   * 展示为全局口径——**不得**把它当单卷命中率（会误导）。解析不到 → 皆为 0。
   */
  function parseRemoteCacheCounters(text) {
    var out = { hits: 0, misses: 0 };
    if (!text) { return out; }
    String(text).split(/\r?\n/).forEach(function (line) {
      var m = /^sproxy_remote_cache_(hits|misses)_total\s+(\d+)/.exec(line);
      if (!m) { return; }
      out[m[1]] = parseInt(m[2], 10) || 0;
    });
    return out;
  }

  /** 全局命中率文案：`命中率 50.0%（hits 4 / misses 4）`；无样本 → 明确文案。 */
  function formatRemoteCacheHitLine(counters) {
    var c = counters || {};
    var total = num(c.hits) + num(c.misses);
    if (total <= 0) { return '命中率 —（/metrics 暂无 sproxy_remote_cache_* 样本）'; }
    return '全局命中率 ' + formatCacheHitRate(c.hits, c.misses) +
      '（hits ' + num(c.hits) + ' / misses ' + num(c.misses) + '）';
  }

  /** local_only 原因分解（key 排序 → 确定性）：`pending_upload 2、remote_existed 1`。 */
  function localOnlyReasonText(reasons) {
    var r = reasons || {};
    var keys = Object.keys(r).filter(function (k) { return num(r[k]) > 0; }).sort();
    return keys.map(function (k) { return k + ' ' + num(r[k]); }).join('、');
  }

  /** 单卷统计文案：`条目 3 · 3.0 KiB · 待补传 1（remote_existed 1）`；不可读 → 明确文案。 */
  function formatCacheVolumeStats(v) {
    if (!v) { return '统计不可用（该卷未启用缓存或池不可用）'; }
    var lo = v.local_only || {};
    var text = '条目 ' + num(v.entries) + ' · ' + formatCacheBytes(num(v.bytes));
    var pending = num(lo.count);
    if (pending > 0) {
      var reasons = localOnlyReasonText(lo.reasons);
      text += ' · 待补传 ' + pending + (reasons ? '（' + reasons + '）' : '');
    }
    return text;
  }

  /** effective_source → 可读文案（排障入口：先看这一行）。 */
  function cacheSourceLabel(source) {
    if (source === 'runtime') { return '运行期覆盖'; }
    if (source === 'baseline') { return '配置文件基线'; }
    return '—';
  }

  /** 声明式基线摘要（enabled/pool/persist_private/purge_on_disable）；缺失 → "—"。 */
  function cacheBaselineText(base) {
    if (!base || typeof base !== 'object') { return '—'; }
    var enabled = base.enabled === false ? '关闭' : '开启';
    var text = enabled + ' · 池 ' + (base.pool || '—');
    if (base.persist_private) { text += ' · 私密卷落盘'; }
    if (base.purge_on_disable) { text += ' · 声明关闭时清空（当前未接线）'; }
    return text;
  }

  /** extra.cache → 摘要（旧版「我的卷」列表的缓存列）：无声明 → "-"。 */
  function cacheExtraText(extra) {
    var c = extra && typeof extra === 'object' ? extra.cache : null;
    if (!c || typeof c !== 'object') { return '-'; }
    var enabled = c.enabled === false ? '已关闭' : '已开启';
    var pool = c.pool ? String(c.pool) : '';
    return pool ? enabled + '（' + pool + '）' : enabled;
  }

  /** 普通清空的确认文案（含待补传警示；远端不受影响）。 */
  function cachePurgeConfirmMessage(volume, stats) {
    var s = stats || {};
    var lo = s.local_only || {};
    var text = '清空卷 "' + String(volume || '') + '" 的本地缓存（' + num(s.entries) + ' 条 · ' +
      formatCacheBytes(num(s.bytes)) + '）？远端数据不受影响，之后访问会重新回填。';
    var pending = num(lo.count);
    if (pending > 0) {
      text += '\n\n其中 ' + pending + ' 条尚未补传远端（local_only，' + formatCacheBytes(num(lo.bytes)) +
        '）：普通清空会被拒绝；确认远端已有正确内容后，可选择强制丢弃本地副本。';
    }
    return text;
  }

  /** 强制丢弃 local_only 的二次确认文案（不可恢复，必须显式警告）。 */
  function cachePurgeForceConfirmMessage(volume, pending) {
    var n = num(pending);
    if (n < 1) { n = 1; }
    return '将强制丢弃卷 "' + String(volume || '') + '" 的 ' + n +
      ' 条尚未补传远端的本地副本（local_only）。\n\n这些副本删除后不可恢复；只有确认远端已存在正确内容时才能继续。';
  }

  var API = {
    formatCacheBytes: formatCacheBytes,
    formatCacheUsage: formatCacheUsage,
    formatCacheHitRate: formatCacheHitRate,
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
    init: init,
    load: load,
  };

  // ---- DOM 装配：控制台「缓存池」分区（纯函数之外的部分；Node 下不执行）----

  function el(id) { return typeof document === 'undefined' ? null : document.getElementById(id); }

  function banner(text, kind) {
    var box = el('v2-cp-state');
    if (!box) { return; }
    box.hidden = !text;
    box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text || '';
  }

  function api() { return typeof window === 'undefined' ? null : window.v2api; }

  function render(pools) {
    var tbody = el('v2-cp-body');
    if (!tbody) { return; }
    tbody.textContent = '';
    pools.forEach(function (p) {
      var tr = document.createElement('tr');
      var name = document.createElement('td'); name.className = 'mono'; name.textContent = p.name;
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
      txt.textContent = formatCacheUsage({ used: p.used, max: p.capacity }) +
        (pct == null ? '' : ' · ' + pct + '%');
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
      tr.appendChild(disks);
      tbody.appendChild(tr);
    });
    var empty = el('v2-cp-empty');
    if (empty) { empty.hidden = pools.length > 0; }
  }

  function load() {
    var a = api();
    if (!a) { return Promise.resolve(); }
    banner('');
    loadHitLine();
    return a.json('GET', '/api/cache/pools')
      .then(function (body) { render(normalizePools(body)); })
      .catch(function (e) {
        // 失败只显 banner：不 render([])，否则刷新失败会把已渲染的池表清空并显示「没有缓存池」
        // （把服务端故障伪装成「未配置」）。
        banner('缓存池列表读取失败：' + (e && e.message ? e.message : e), 'warn');
      });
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

  var inited = false;
  function init() {
    if (inited) { return load(); }
    inited = true;
    var r = el('v2-cp-refresh');
    if (r) { r.addEventListener('click', function () { load(); }); }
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
    module.exports.cachePurgeForceConfirmMessage = cachePurgeForceConfirmMessage;
  }
})();
