// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// console-format.js —— v2 控制台「深链/筛选」纯函数层（无 DOM、无网络、无共享可变状态）。
//
// 从 v2/console.js 抽出（2026-12-18）：纯函数与 DOM 装配分离，便于单测与复用。
// 只收录**确实无副作用**的函数：域分区判定、hash 解析、查询串编解码、体积区间、
// 重试动作选取、枚举标签/配色、事项→任务 id 提取；凡读写共享可变状态
// （tasks/issues/pane）或操作 DOM 的一律留在 console.js。
//
// 发布点：浏览器挂 `globalThis.v2consoleFormat`；Node 经 `module.exports` 供 `node --test`。
// 加载顺序：本文件必须早于 v2/console.js（见 v2/index.html）。
'use strict';

(function () {
  'use strict';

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

  function issueTaskID(it) {
    var m = /task=([^\s；]+)/.exec(String(it.detail || ''));
    return m ? m[1] : '';
  }

  var API = {
    DOMAIN_SECTIONS: DOMAIN_SECTIONS, DOMAIN_DEFAULT: DOMAIN_DEFAULT,
    domainOf: domainOf, parseParams: parseParams, parseConsoleHash: parseConsoleHash,
    queryOf: queryOf, SIZE_RANGES: SIZE_RANGES, sizeQuery: sizeQuery,
    pickRetryAction: pickRetryAction, issueKindLabel: issueKindLabel,
    issueStatusLabel: issueStatusLabel, issueStatusClass: issueStatusClass,
    issueTaskID: issueTaskID
  };

  if (typeof globalThis !== 'undefined') { globalThis.v2consoleFormat = API; }
  // CJS 静态命名导出：node --test 里可 import { parseConsoleHash } from './console-format.js'
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = API;
    module.exports.domainOf = domainOf;
    module.exports.parseParams = parseParams;
    module.exports.parseConsoleHash = parseConsoleHash;
    module.exports.queryOf = queryOf;
    module.exports.sizeQuery = sizeQuery;
    module.exports.pickRetryAction = pickRetryAction;
    module.exports.issueKindLabel = issueKindLabel;
    module.exports.issueStatusLabel = issueStatusLabel;
    module.exports.issueStatusClass = issueStatusClass;
    module.exports.issueTaskID = issueTaskID;
  }
})();
