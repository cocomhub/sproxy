// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 状态横幅的**唯一渲染实现**（`v2banner`）。
//
// 动机（2026-11-30 实测，同一类漂移踩了两次）：
//   每个视图都自己写了一份 `banner()`：
//
//	var box = el('v2-xx-state');
//	box.hidden = !text;
//	box.className = 'banner' + (kind === 'warn' ? ' banner-warn' : '');
//	box.textContent = text || '';
//
//   12 份几乎相同、但**逐份演化**的实现。结果：
//   ① `#1399` 给横幅加「技术原文进 title」时，只改了 8 份，其余静默丢原文（#1401 才补齐）；
//   ② `#1402` 的「中文消息直接展示」也要逐份过一遍。
//
// 各视图差异只有「哪个元素」「参数顺序」两点 ⇒ 抽成 `show(box, text, opts)`：
//   - `kind`：`'warn'` 加 `banner-warn` 类；
//   - `tech`：技术原文 → `title`（空则移除，避免残留旧值误导）。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2banner = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /**
   * 渲染一条状态横幅。
   *
   * @param {HTMLElement|null} box 目标元素（各视图自己的 `#v2-xx-state`）
   * @param {string} text 文案；空串/falsy ⇒ 隐藏
   * @param {{kind?:string, tech?:string}} [opts]
   */
  function show(box, text, opts) {
    if (!box) { return; }
    var o = opts || {};
    if (!text) {
      box.hidden = true;
      box.textContent = '';
      if (box.removeAttribute) { box.removeAttribute('title'); }
      return;
    }
    box.hidden = false;
    box.className = 'banner' + (o.kind === 'warn' ? ' banner-warn' : '');
    box.textContent = text;
    if (o.tech) { box.title = o.tech; }
    else if (box.removeAttribute) { box.removeAttribute('title'); }
  }

  return { show: show };
});
