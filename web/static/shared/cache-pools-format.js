// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache-pools-format.js —— 「远程卷本地缓存」纯函数层（无 DOM、无网络）。
// 从 cache-pools.js 抽出（2026-12-18）：纯函数与 DOM 装配分离，便于测试与复用。
// 唯一发布点：浏览器挂 globalThis.cachePoolsFormat；Node 经 module.exports 供 node --test。
'use strict';

// cacheTp：整句模板 + 命名占位符。
// 唯一实现在 `v2/dom.js` 的 `tp`（v2 页面直接复用）；本文件同时被**旧版 v1 页面**加载，
// 那里没有 v2dom ⇒ 保留这段最小兜底（必须模板的原因：`'落盘 ' + n + ' 次（…）'` 这类拼接句
// 在英文模式下永远命中不到词典）。
function cacheTp(tpl, params) {
  if (typeof window !== 'undefined' && window.v2dom && window.v2dom.tp) {
    return window.v2dom.tp(tpl, params);
  }
  var out = String(tpl == null ? '' : tpl);
  Object.keys(params || {}).forEach(function (k) {
    out = out.split('{{' + k + '}}').join(String(params[k]));
  });
  return out;
}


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
    // 用量百分比与命中率是两个正交维度：都必须带标签，否则「… / 2GiB · 100.0% · 0%」
    // 会被读成「2GiB 已用 100%」（实测新人误判池满）。
    if (max > 0) {
      text += '（' + cacheTp('使用 {{pct}}%', { pct: Math.min(100, Math.round(used / max * 100)) }) + '）';
    }
    var total = num(u.hits) + num(u.misses);
    if (total > 0) { text += ' · ' + cacheTp('命中率 {{pct}}', { pct: formatCacheHitRate(u.hits, u.misses) }); }
    return text;
  }

  /** fmtNanos 把纳秒渲染成可读耗时（≥1ms 用 ms，≥1µs 用 µs，否则 ns；各 1 位小数）。 */
  function fmtNanos(n) {
    var v = num(n);
    if (v <= 0) { return '0'; }
    if (v >= 1e6) { return (v / 1e6).toFixed(1) + 'ms'; }
    if (v >= 1e3) { return (v / 1e3).toFixed(0) + 'µs'; }
    return v + 'ns';
  }

  /**
   * formatPoolOps 把 `GET /api/cache/pools` 的 `ops` 分区渲染成一行诊断文本。
   *
   * 为什么需要（2026-12-03）：服务端自始就暴露 `ops`（落盘次数/峰值耗时、Snapshot 调用、
   * 淘汰轮次与条数、核对轮次与耗时），但**没有任何消费方**——运维排查「命中读抖动 /
   * 纯读重写整库」时只能自己算 `/metrics`。这里补上唯一展示点。
   *
   * 无样本（全 0/缺省）⇒ 返回空串，UI 不渲染「0ms」这种无意义行。
   */
  function formatPoolOps(ops) {
    var o = ops || {};
    var parts = [];
    var flushed = num(o.flushes) + num(o.access_flushes);
    if (flushed > 0 || num(o.snapshot_calls) > 0) {
      parts.push(cacheTp('落盘 {{n}} 次（峰值 {{peak}}，快照 {{snap}} 次 / 峰值 {{snapPeak}}）', {
        n: flushed, peak: fmtNanos(o.flush_nanos_max),
        snap: num(o.snapshot_calls), snapPeak: fmtNanos(o.snapshot_nanos_max)
      }));
    }
    if (num(o.evict_rounds) > 0) {
      parts.push(cacheTp('淘汰 {{rounds}} 轮 / {{entries}} 条（峰值 {{peak}}）', {
        rounds: num(o.evict_rounds), entries: num(o.evict_entries), peak: fmtNanos(o.evict_nanos_max)
      }));
    }
    if (num(o.verify_rounds) > 0) {
      parts.push('核对 ' + num(o.verify_rounds) + ' 轮（峰值 ' + fmtNanos(o.verify_nanos_max) + '）');
    }
    return parts.join(' · ');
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
        localOnly: num(p.awaiting_upload),
        hits: num(p.hits),
        misses: num(p.misses),
        // ui_owned：只有 UI 创建的池允许删除（YAML 声明必须改配置文件）。
        ui_owned: p.ui_owned === true,
        // ops：性能观测（落盘/淘汰/核对的次数与峰值耗时）——原样透传，由 formatPoolOps 渲染。
        ops: p.ops && typeof p.ops === 'object' ? p.ops : null,
        // volumes：引用该池的卷（声明 ∪ 已装饰）。删池会因「仍被引用」409，所以删除前
        // 必须先能看到「谁在用」——否则只能靠 409 文案反推。
        volumes: Array.isArray(p.volumes) ? p.volumes.map(String).filter(Boolean) : [],
        // config：池的**声明配置回显**（default_action/policy/watermark/持久化来源）。
        // 此前只透传用量，UI 无法回答「这个池的规则是什么、重启后还在不在」。
        config: normalizePoolConfig(p.config),
        storages: storages.filter(Boolean).map(normalizeStorage),
      };
    });
  }

  /** 使用该池的卷摘要：`被 2 个卷使用：a, b` / `未被任何卷引用（可安全删除）`。 */
  function formatPoolVolumes(vols) {
    var list = Array.isArray(vols) ? vols : [];
    if (list.length === 0) { return '未被任何卷引用（可安全删除）'; }
    return '被 ' + list.length + ' 个卷使用：' + list.join(', ');
  }

  /** 池声明配置的归一化（snake_case → camelCase；缺字段 → 空/0，不编造）。 */
  function normalizePoolConfig(c) {
    var o = c && typeof c === 'object' ? c : {};
    var matches = Array.isArray(o.policy_match) ? o.policy_match.map(String) : [];
    return {
      defaultAction: String(o.default_action == null ? '' : o.default_action),
      watermark: Number(o.watermark) || 0,
      reserveMin: num(o.reserve_min),
      maxEntryBytes: num(o.max_entry_bytes),
      maxBytes: num(o.max_bytes),
      ttlVerifySec: num(o.ttl_verify_seconds),
      verifyBudget: num(o.verify_budget),
      policyRules: num(o.policy_rules),
      policyMatch: matches,
      // persisted：`ui` = Web UI 创建（覆盖文件，重启自动恢复）；`yaml` = 配置文件声明。
      persisted: String(o.persisted == null ? '' : o.persisted),
    };
  }

  /** 持久化来源文案：让运维一眼看出「重启后这个池还在不在、能不能从这里删」。 */
  function formatPoolPersisted(cfg) {
    var c = cfg || {};
    switch (c.persisted) {
      case 'ui': return 'UI 创建 · 已持久化（重启自动恢复）';
      case 'yaml': return '配置文件声明（改 sproxy.yaml）';
      case 'unknown': return '来源未知';
      default: return '';
    }
  }

  /** 声明配置摘要：`nocache · 1 条规则 ^s/ · 水位 0.75 · 单条上限 128 MiB`（缺项不占位）。 */
  /**
   * 声明配置摘要：`nocache · 1 rule ^s/ · wm 0.75 · entry≤128.0 MiB · verify 24h`。
   *
   * 为什么用**技术字段名**（default/wm/entry/verify）而不是中文标签：这行是动态拼接
   * （多个前缀 + 变量），英文模式下 i18n 只能替换「最长前缀/后缀」，中间的 ` 条规则 `
   * 会残留 ⇒ 用 ASCII 技术名既免翻译、又和配置文件里的键名一一对应，运维对照更容易。
   * 中文语义放在 `formatPoolPersisted` 这类**整串可翻译**的位置。缺项不占位。
   */
  function formatPoolConfigLine(cfg) {
    var c = cfg || {};
    var parts = [];
    if (c.defaultAction) { parts.push(c.defaultAction); }
    if (c.policyRules > 0 || c.policyMatch.length > 0) {
      var who = c.policyMatch.length > 0 ? ' ' + c.policyMatch.join(' / ') : '';
      parts.push(c.policyRules + ' rule' + (c.policyRules === 1 ? '' : 's') + who);
    }
    if (c.watermark > 0) { parts.push('wm ' + c.watermark); }
    if (c.reserveMin > 0) { parts.push('reserve ' + formatCacheBytes(c.reserveMin)); }
    if (c.maxEntryBytes > 0) { parts.push('entry≤' + formatCacheBytes(c.maxEntryBytes)); }
    if (c.ttlVerifySec > 0) { parts.push('verify ' + c.ttlVerifySec + 's'); }
    return parts.join(' · ');
  }

  /**
   * 未解析原因文案：`not_found=43`（按名排序；空/未知 ⇒ 空串，不占位）。
   *
   * 与服务端 `unresolved_reasons`、CLI `formatUnresolvedReasons` 同口径。
   */
  function formatUnresolvedReasons(reasons) {
    if (!reasons || typeof reasons !== 'object') { return ''; }
    var keys = Object.keys(reasons).sort();
    if (keys.length === 0) { return ''; }
    return keys.map(function (k) { return k + '=' + num(reasons[k]); }).join(' ');
  }

  /** 单盘用量文案：`#0 · 3.0 KiB / 4.0 KiB · /cache/a`（不可用显式标注）。 */
  function formatStorageText(s) {
    var st = s || {};
    var cap = num(st.maxBytes);
    var text = '#' + num(st.index) + ' · ' + formatCacheBytes(num(st.used)) + ' / ' +
      (cap > 0 ? formatCacheBytes(cap) : '不限');
    if (st.root) { text += ' · ' + String(st.root); }
    // 后缀整句走模板：直接拼 `（不可用）` 时英文模式整串查不到词典（实测残留）。
    if (st.unavailable) { text = cacheTp('{{base}}（不可用）', { base: text }); }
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

  /** awaiting_upload 原因分解（key 排序 → 确定性）：`pending_upload 2、remote_existed 1`。 */
  function localOnlyReasonText(reasons) {
    var r = reasons || {};
    var keys = Object.keys(r).filter(function (k) { return num(r[k]) > 0; }).sort();
    return keys.map(function (k) { return k + ' ' + num(r[k]); }).join('、');
  }

  /** 单卷统计文案：`条目 3 · 3.0 KiB · 待补传 1（remote_existed 1）`；不可读 → 明确文案。 */
  function formatCacheVolumeStats(v) {
    if (!v) { return '统计不可用（该卷未启用缓存或池不可用）'; }
    var lo = v.awaiting_upload || {};
    var text = '条目 ' + num(v.entries) + ' · ' + formatCacheBytes(num(v.bytes));
    // **按状态分桶**：服务端 `states` 一直有（clean/awaiting_upload/unverified 各自的条目与字节），
    // 但此前只展示总数——运维看不出「这堆字节里有多少是尚未上传的唯一副本」。
    var states = v.states || {};
    var buckets = [];
    var order = [
      ['clean', '已一致'], ['awaiting_upload', '待补传'], ['unverified', '待核对'],
    ];
    order.forEach(function (kv) {
      var st = states[kv[0]];
      if (st && num(st.entries) > 0) {
        buckets.push(kv[1] + ' ' + num(st.entries) + '（' + formatCacheBytes(num(st.bytes)) + '）');
      }
    });
    if (buckets.length > 0) { text += ' · ' + buckets.join(' / '); }
    var pending = num(lo.count);
    if (pending > 0) {
      var reasons = localOnlyReasonText(lo.reasons);
      text += ' · 待补传原因 ' + (reasons || '未分类');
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
    var lo = s.awaiting_upload || {};
    var text = '清空卷 "' + String(volume || '') + '" 的本地缓存（' + num(s.entries) + ' 条 · ' +
      formatCacheBytes(num(s.bytes)) + '）？远端数据不受影响，之后访问会重新回填。';
    var pending = num(lo.count);
    if (pending > 0) {
      text += '\n\n其中 ' + pending + ' 条尚未补传远端（awaiting_upload，' + formatCacheBytes(num(lo.bytes)) +
        '）：普通清空会被拒绝；确认远端已有正确内容后，可选择强制丢弃本地副本。';
    }
    return text;
  }

  /** 强制丢弃 awaiting_upload 的二次确认文案（不可恢复，必须显式警告）。 */
  function cachePurgeForceConfirmMessage(volume, pending) {
    var n = num(pending);
    if (n < 1) { n = 1; }
    return '将强制丢弃卷 "' + String(volume || '') + '" 的 ' + n +
      ' 条尚未补传远端的本地副本（awaiting_upload）。\n\n这些副本删除后不可恢复；只有确认远端已存在正确内容时才能继续。';
  }


  /**
   * poolUsageSnippet 生成「把池绑定到卷」的配置片段（可复制）：
   * 缓存池与卷的绑定可在卷配置 / 建卷时声明（`volumes[].extra.cache.pool`），也可在卷详情
   * 缓存分区运行期切换（立即生效并持久化）；缓存池本身可在运行期建/删。
   * 密文目标卷（secretdata 的 target 在网盘根 s/ 等非 user 桶路径）还需 cipher_prefixes。
   */
  function poolUsageSnippet(poolName) {
    var n = String(poolName == null ? '' : poolName).trim() || '<池名>';
    return [
      '# 合并到 sproxy.yaml 对应卷的 extra 下，重启服务后生效：',
      'volumes:',
      '  - name: <卷名>',
      '    extra:',
      '      cache:',
      '        pool: ' + n,
      '# 若该卷是 secretdata 的密文目标（内容不在 <owner>/user/ 下，例如网盘根 s/）：',
      '# 在同级 cache 下再加： cipher_prefixes: ["s"]',
    ].join('\n');
  }

  // ---- 池管理 / 条目浏览器纯函数（Node 可测；DOM 装配在下方）----

  /** 条目状态的中文说明（与 pkg/volume/cache 的三种持久状态一一对应）。 */
  function formatEntryState(state) {
    switch (String(state || '')) {
      case 'clean': return 'clean（已与远端一致）';
      case 'awaiting_upload': return 'awaiting_upload（待补传）';
      case 'unverified': return 'unverified（待核对）';
      default: return String(state || '—');
    }
  }

  /** 构造条目列举查询串（空值省略；limit 由服务端再夹到 200）。 */
  function buildEntriesQuery(filters, offset, limit) {
    var f = filters || {};
    var parts = [];
    if (f.volume) { parts.push('volume=' + encodeURIComponent(String(f.volume))); }
    if (f.state) { parts.push('state=' + encodeURIComponent(String(f.state))); }
    if (f.prefix) { parts.push('prefix=' + encodeURIComponent(String(f.prefix))); }
    if (f.sort) { parts.push('sort=' + encodeURIComponent(String(f.sort))); }
    parts.push('offset=' + num(offset));
    parts.push('limit=' + num(limit));
    return parts.join('&');
  }

  /** 构造内容片段查询串（volume/path 必填；range 夹到 [0, 65536]）。 */
  function buildContentQuery(volume, path, offset, length) {
    var r = clampEntryRange(offset, length, 0);
    return 'volume=' + encodeURIComponent(String(volume || '')) +
      '&path=' + encodeURIComponent(String(path || '')) +
      '&offset=' + r.offset + '&length=' + r.length;
  }

  /** 夹取内容片段范围：offset ≥ 0；length ∈ [1, 65536]（服务端上限一致）。 */
  function clampEntryRange(offset, length, size) {
    var off = Math.max(0, Math.floor(num(offset)));
    var len = Math.floor(num(length));
    if (!(len > 0)) { len = 4096; }
    if (len > 65536) { len = 65536; }
    var total = Math.floor(num(size));
    if (total > 0 && off > total) { off = total; }
    return { offset: off, length: len };
  }

  /** 计算上一段/下一段的 offset（下一页越过末尾时保持原 offset，避免空页）。 */
  function stepEntryOffset(offset, length, size, dir) {
    var r = clampEntryRange(offset, length, 0);
    var total = Math.floor(num(size));
    var next = r.offset + (dir < 0 ? -r.length : r.length);
    if (next < 0) { next = 0; }
    if (total > 0 && next > total) { next = r.offset; }
    return next;
  }

  /**
   * 把 hex+ASCII 渲染为按 16 字节一行的转储（offset 前缀为绝对偏移）。
   * 服务端已给出 hex 与等长 ASCII 视图；这里只做分行对齐，不重新解释字节。
   */
  function formatHexDump(hex, ascii, baseOffset) {
    var h = String(hex || '');
    var a = String(ascii || '');
    var off = Math.max(0, Math.floor(num(baseOffset)));
    var lines = [];
    for (var i = 0; i < h.length; i += 32) {
      var rowHex = h.slice(i, i + 32);
      var rowAscii = a.slice(i / 2, i / 2 + 16);
      var groups = [];
      for (var j = 0; j < rowHex.length; j += 4) { groups.push(rowHex.slice(j, j + 4)); }
      lines.push(hexOffset(off + i / 2) + '  ' + padRight(groups.join(' '), 40) + '  |' + rowAscii + '|');
    }
    return lines;
  }

  /** 8 位十六进制偏移（转储行前缀）。 */
  function hexOffset(n) {
    var v = Math.max(0, Math.floor(num(n))).toString(16);
    while (v.length < 8) { v = '0' + v; }
    return v;
  }

  function padRight(s, width) {
    var out = String(s || '');
    while (out.length < width) { out += ' '; }
    return out;
  }

  /** 池是否可经 UI 删除（只有 UI 创建的池允许；YAML 声明必须改配置）。 */
  function poolDeletable(pool) {
    return !!(pool && pool.ui_owned);
  }

  /**
   * 校验并构造「新建缓存池」请求体（纯函数，供表单与测试共用）。
   * 返回 {ok:true,payload} 或 {ok:false,error}。
   */
  function buildPoolCreatePayload(values) {
    var v = values || {};
    var name = String(v.name || '').trim();
    var path = String(v.path || '').trim();
    var rawMax = Number(v.maxMiB);
    if (v.maxMiB !== '' && v.maxMiB != null && (!isFinite(rawMax) || rawMax < 0)) {
      return { ok: false, error: '容量上限不能为负（0 = 按物理可用）' };
    }
    var maxMiB = isFinite(rawMax) && rawMax > 0 ? Math.floor(rawMax) : 0;
    if (!name) { return { ok: false, error: '必须填写池名' }; }
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(name)) {
      return { ok: false, error: '池名只能包含字母/数字/._-，且不能以符号开头' };
    }
    if (!path) { return { ok: false, error: '必须填写缓存目录（绝对路径）' }; }
    // 绝对路径校验前置：服务端同样 fail-closed，但往返一次 400 的体验差（错误文案常在
    // banner 里一闪而过）。Unix `/x`、Windows `C:\x` 或 `C:/x`、UNC `\\srv\share` 都算绝对。
    var isAbs = path.charAt(0) === '/' ||
      /^[A-Za-z]:[\\/]/.test(path) ||
      (path.length >= 2 && path.charAt(0) === '\\' && path.charAt(1) === '\\');
    if (!isAbs) {
      return { ok: false, error: '缓存目录必须是绝对路径（如 /var/cache/sproxy 或 D:\\cache）' };
    }
    var payload = {
      name: name,
      storages: [{ path: path, max_bytes: maxMiB * 1024 * 1024 }],
      default_action: String(v.defaultAction || 'cache'),
    };
    var match = String(v.match || '').trim();
    if (match) {
      payload.policy = [{ match: match, action: 'cache' }];
    }
    return { ok: true, payload: payload };
  }

  var API = {
    num: num, cacheTp: cacheTp, formatCacheBytes: formatCacheBytes,
    formatCacheHitRate: formatCacheHitRate, formatCacheUsage: formatCacheUsage,
    fmtNanos: fmtNanos, formatPoolOps: formatPoolOps, poolUsagePct: poolUsagePct,
    normalizeStorage: normalizeStorage, normalizePools: normalizePools,
    formatPoolVolumes: formatPoolVolumes, normalizePoolConfig: normalizePoolConfig,
    formatPoolPersisted: formatPoolPersisted, formatPoolConfigLine: formatPoolConfigLine,
    formatUnresolvedReasons: formatUnresolvedReasons, formatStorageText: formatStorageText,
    parseRemoteCacheCounters: parseRemoteCacheCounters, formatRemoteCacheHitLine: formatRemoteCacheHitLine,
    localOnlyReasonText: localOnlyReasonText, formatCacheVolumeStats: formatCacheVolumeStats,
    cacheSourceLabel: cacheSourceLabel, cacheBaselineText: cacheBaselineText,
    cacheExtraText: cacheExtraText, cachePurgeConfirmMessage: cachePurgeConfirmMessage,
    cachePurgeForceConfirmMessage: cachePurgeForceConfirmMessage, poolUsageSnippet: poolUsageSnippet,
    formatEntryState: formatEntryState, buildEntriesQuery: buildEntriesQuery,
    buildContentQuery: buildContentQuery, clampEntryRange: clampEntryRange,
    stepEntryOffset: stepEntryOffset, formatHexDump: formatHexDump, hexOffset: hexOffset,
    padRight: padRight, poolDeletable: poolDeletable, buildPoolCreatePayload: buildPoolCreatePayload,
  };

  if (typeof globalThis !== 'undefined') { globalThis.cachePoolsFormat = API; }
  // CJS 静态命名导出：node --test 里可 import { formatCacheUsage } from './cache-pools-format.js'
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = API;
    module.exports.num = num;
    module.exports.cacheTp = cacheTp;
    module.exports.formatCacheBytes = formatCacheBytes;
    module.exports.formatCacheUsage = formatCacheUsage;
    module.exports.formatCacheHitRate = formatCacheHitRate;
    module.exports.formatPoolOps = formatPoolOps;
    module.exports.formatPoolVolumes = formatPoolVolumes;
    module.exports.formatUnresolvedReasons = formatUnresolvedReasons;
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
