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
    // `error` 与 `warn` 是**同一语义的两种调用写法**（各视图历史遗留）：两者都必须拿到警示样式，
    // 否则 `kind:'error'` 的失败提示会渲染成普通中性横幅（实测 files-view/transfer 都传 'error'）。
    var alarm = o.kind === 'warn' || o.kind === 'error';
    box.className = 'banner' + (alarm ? ' banner-warn' : '');
    box.textContent = text;
    // 可选「重试」动作：读取失败后用户只能切走再切回（或找页内刷新按钮）才能重试。
    // 注意仍用 textContent 写入文案（防 XSS），按钮是 createElement 构造的。
    var doc = box.ownerDocument || (typeof document !== 'undefined' ? document : null);
    if (doc && typeof o.retry === 'function') {
      box.textContent = '';
      var span = doc.createElement('span');
      span.textContent = text;
      box.appendChild(span);
      var retry = doc.createElement('button');
      retry.type = 'button';
      retry.className = 'btn btn-ghost btn-sm';
      retry.style.marginLeft = '8px';
      retry.textContent = '重试';
      retry.addEventListener('click', function () {
        box.hidden = true;
        box.textContent = '';
        o.retry();
      });
      box.appendChild(retry);
    }
    if (o.tech) { box.title = o.tech; }
    else if (box.removeAttribute) { box.removeAttribute('title'); }
    // 横幅是**动态写入**的（保存失败 / 读取失败），必须让读屏能播报：
    //  - `role="status"` 只在**初始**渲染时建立 live region；已存在的容器改文本**不一定**播报
    //    （实测 `#v2-meta-state` 有 role=status 却 `aria-live=null`）；
    //  - `aria-invalid` / `aria-describedby` 让"哪个字段错了"可被读屏关联（WCAG 3.3.1）。
    //
    // 仅在**错误**时挂 `aria-live="assertive"`（打断当前播报，比 polite 更快被注意到）；
    // 成功/中性信息用 polite，避免打断用户。
    if (box.setAttribute) {
      box.setAttribute('aria-live', alarm ? 'assertive' : 'polite');
      box.setAttribute('aria-atomic', 'true');
    }
    // 可选：关联到具体输入（`aria-invalid` + `aria-describedby`）。
    if (o.fieldId && o.fieldId.nodeType === 1) {
      var field = o.fieldId;
      var id = box.id || '';
      if (id) {
        field.setAttribute('aria-invalid', alarm ? 'true' : 'false');
        field.setAttribute('aria-describedby', id);
      }
    }
  }

  /**
   * bind 返回「固定目标」的横幅写入函数：`bind('v2-xx-state') → fn(text, kind, tech)`。
   *
   * 为什么需要（2026-12-13 收敛）：9 个视图各自抄了一份逐字相同的 `banner(text, kind, tech)`
   * 包装（只差 boxId），既有 12 份实现、三种参数顺序（`(kind,text,…)` / `(id,text,kind,tech)`）
   * —— 新增视图必然再抄一份，且签名漂移让「统一挂 aria-live / retry / field 关联」无法一次生效。
   */
  /**
   * writeById 按 id 写横幅（**目标在运行时才确定**的场景用；固定目标用 `bind`）。
   *
   * 收敛边界：`show` 只接受元素，视图里出现 `v2banner.show(el(id), …)` 就是又抄了一遍
   * 「查元素 + 造 opts」——本仓 3 处（控制台当前分区、mesh 多目标、卷分区可选目标）。
   */
  function writeById(id, text, kind, tech, extra) {
    var doc = (typeof document !== 'undefined') ? document : null;
    var box = doc ? doc.getElementById(id) : null;
    var o = extra || {};
    show(box, text, { kind: kind, tech: tech, retry: o.retry, fieldId: o.fieldId });
  }

  function bind(id) {
    return function (text, kind, tech, extra) {
      writeById(id, text, kind, tech, extra);
    };
  }

  return { show: show, bind: bind, writeById: writeById };
});
