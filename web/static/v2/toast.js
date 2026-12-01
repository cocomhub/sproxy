// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 统一 toast（A7 收官）：**失败必须常驻**，且同类重复消息要合并。
//
// 背景（2026-11-30 体验审计，两个真实缺陷）：
//  1. 所有 toast 一律 4s 后自动消失 —— 失败提示（删除失败/上传失败/服务端 5xx 原因）
//     在用户读之前就没了，等于没提示。parity 表 A7 的「需支持失败常驻」一直未做。
//  2. 轮询类失败（云任务刷新 5s、链式下载 tick 3s）每次失败都追加一条 ⇒ 断网一分钟
//     能堆 20 条同样文案，把页面右下角糊死。
//
// 设计：
//  - 严重度决定处置：`bad`（失败）常驻 + 手动关闭；`warn` 8s；`ok`/`info` 4s；
//  - **同文案合并**：2s 内重复的 `kind+msg` 不再新建，改为在原条上加「×N」并重置计时；
//  - 可见条数上限（4），超限时**先撤非常驻**的旧条；只有全是常驻时才撤最早一条
//    —— 保证「最新失败」永远看得见；
//  - 容器 `aria-live="polite"`，失败条额外 `role="alert"`（读屏会打断播报）。
//
// 纯逻辑（policy/mergeKey/describe/plan）可被 node --test 直接覆盖；DOM 部分只做渲染。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2toastCore = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** 允许多久内把「同样文案」算作同一条（合并而非新增）。 */
  var MERGE_WINDOW_MS = 2000;
  /** 同时可见的最大条数。 */
  var MAX_VISIBLE = 4;

  /** 严重度 → 处置。persist 为真表示**不自动消失**。 */
  function policy(kind) {
    if (kind === 'bad' || kind === 'error') { return { persist: true, ttl: 0, alert: true }; }
    if (kind === 'warn') { return { persist: false, ttl: 8000, alert: false }; }
    return { persist: false, ttl: 4000, alert: false };
  }

  /** 合并键：同严重度 + 同文案 ⇒ 同一条。 */
  function mergeKey(kind, msg) {
    return String(kind || 'info') + '\u0000' + String(msg || '');
  }

  /** 展示文本：重复次数 >1 时后缀「×N」。 */
  function describe(msg, count) {
    var base = String(msg == null ? '' : msg);
    var n = Number(count) || 1;
    return n > 1 ? (base + ' ×' + n) : base;
  }

  /**
   * 计算「加一条新 toast 之后」应当撤掉哪些旧条。
   *
   * @param {Array<{kind:string,seq:number}>} existing 现有条（按创建顺序）
   * @param {number} limit 上限
   * @returns {{drop:number|null}} drop 为要撤掉的 seq（null = 不必撤）
   *
   * 优先撤**非常驻**里最早的那条；若全部常驻，才撤最早的一条（保证最新失败可见）。
   */
  function planDrop(existing, limit) {
    var list = Array.isArray(existing) ? existing : [];
    var max = Number(limit) > 0 ? Number(limit) : MAX_VISIBLE;
    if (list.length < max) { return { drop: null }; }
    var i;
    for (i = 0; i < list.length; i++) {
      if (!policy(list[i].kind).persist) { return { drop: list[i].seq }; }
    }
    return { drop: list.length ? list[0].seq : null };
  }

  return {
    MERGE_WINDOW_MS: MERGE_WINDOW_MS,
    MAX_VISIBLE: MAX_VISIBLE,
    policy: policy,
    mergeKey: mergeKey,
    describe: describe,
    planDrop: planDrop
  };
});

// ---------- DOM 渲染（浏览器） ----------
(function (root) {
  if (typeof root.document === 'undefined') { return; }
  var core = root.v2toastCore;
  if (!core) { return; }

  /** 已挂的条：key → {el, seq, kind, timer, count}。 */
  var live = new Map();
  var seqCounter = 0;

  function ensureBox() {
    var box = root.document.getElementById('v2-toasts');
    if (box) { return box; }
    box = root.document.createElement('div');
    box.className = 'toasts';
    box.id = 'v2-toasts';
    box.setAttribute('role', 'status');
    box.setAttribute('aria-live', 'polite');
    root.document.body.appendChild(box);
    return box;
  }

  function snapshot() {
    var out = [];
    live.forEach(function (v) { out.push({ kind: v.kind, seq: v.seq }); });
    out.sort(function (a, b) { return a.seq - b.seq; });
    return out;
  }

  function removeSeq(seq) {
    live.forEach(function (v, k) {
      if (v.seq === seq) {
        v.el.remove();
        live.delete(k);
      }
    });
  }

  function schedule(v, ttl) {
    if (v.timer) { root.clearTimeout(v.timer); v.timer = null; }
    if (!ttl) { return; }
    v.timer = root.setTimeout(function () { removeSeq(v.seq); }, ttl);
  }

  function addClose(v) {
    var btn = root.document.createElement('button');
    btn.type = 'button';
    btn.className = 'toast-x';
    btn.setAttribute('aria-label', '关闭');
    btn.textContent = '\u00d7';
    btn.addEventListener('click', function () { removeSeq(v.seq); });
    v.el.appendChild(btn);
  }

  /**
   * 显示一条 toast。
   * @param {string} kind ok|bad|warn|info
   * @param {string} msg 文案（失败带服务端原因）
   */
  function show(kind, msg, tech) {
    var k = kind || 'info';
    var text = String(msg == null ? '' : msg);
    if (!text) { return; }
    var pol = core.policy(k);
    var key = core.mergeKey(k, text);
    var box = ensureBox();
    var now = Date.now();

    var prev = live.get(key);
    if (prev && (now - prev.at) <= core.MERGE_WINDOW_MS) {
      // 同文案合并：加计数 + 重置计时（持续失败时表现为稳定的「×N」而不是刷屏）。
      prev.count += 1;
      prev.at = now;
      if (tech && !prev.tech) { prev.tech = String(tech); prev.el.title = prev.tech; }
      var label = prev.el.querySelector('.toast-text');
      if (label) { label.textContent = core.describe(text, prev.count); }
      schedule(prev, pol.ttl);
      return;
    }

    var plan = core.planDrop(snapshot(), core.MAX_VISIBLE);
    if (plan.drop != null) { removeSeq(plan.drop); }

    var el = root.document.createElement('div');
    el.className = 'toast ' + k;
    if (pol.persist) { el.setAttribute('role', 'alert'); }
    // 技术原文（服务端原始错误）挂 title：正文只给用户语言，排障时悬停可见。
    if (tech) { el.title = String(tech); }
    var span = root.document.createElement('span');
    span.className = 'toast-text';
    span.textContent = core.describe(text, 1);
    el.appendChild(span);
    box.appendChild(el);

    var v = { el: el, seq: ++seqCounter, kind: k, count: 1, at: now, timer: null, tech: tech || '' };
    live.set(key, v);
    if (pol.persist) { addClose(v); }
    schedule(v, pol.ttl);
  }

  root.v2toast = show;
  root.v2toastCore = core;
  root.v2toastShow = show;
})(typeof self !== 'undefined' ? self : this);
