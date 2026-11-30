// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 旧页 → v2 的提示条（一次性、可关闭，**不自动跳转**）。
//
// 为什么需要（2026-11-30 收敛评估 S1）：v2 已是默认入口，但旧页仍会被书签/外部链接直达。
// 直接 301 跳转会打断既有自动化与用户回退路径；只在旧页顶部给一行**可关闭**的提示，
// 用户自愿点过去即可。
//
// 存储：`localStorage['sproxy_legacy_v2_hint'] = 'off'` —— 关掉后不再出现（用户已知道）。
// 无 localStorage（隐私模式/禁用）时退化为"每次都显示但可直接忽略"（不报错）。
'use strict';

(function () {
  if (typeof document === 'undefined') { return; }
  var KEY = 'sproxy_legacy_v2_hint';

  function dismissed() {
    try {
      return window.localStorage && window.localStorage.getItem(KEY) === 'off';
    } catch (e) {
      return false; // 隐私模式：当成未关闭（提示仍可见，但不写存储）
    }
  }

  function dismiss() {
    try {
      if (window.localStorage) { window.localStorage.setItem(KEY, 'off'); }
    } catch (e) {
      /* 存储不可用：仅本次会话关闭，不报错 */
    }
  }

  /** build 返回提示条元素（不插入 DOM），供接入点决定挂在哪。 */
  function build() {
    var bar = document.createElement('div');
    bar.id = 'v2-entry-hint';
    bar.setAttribute('role', 'status');
    bar.style.cssText = 'display:flex;align-items:center;gap:10px;flex-wrap:wrap;' +
      'margin:0 0 12px;padding:8px 12px;font-size:13px;border:1px solid var(--border);' +
      'border-radius:8px;background:var(--surface-2,#f6f7f9);';

    var text = document.createElement('span');
    text.textContent = '新版界面（v2）已可用：更快的列表、可下钻的概览、更好的移动端体验。';
    bar.appendChild(text);

    var go = document.createElement('a');
    go.id = 'v2-entry-go';
    go.href = '/ui/v2/';
    go.textContent = '打开新版 →';
    go.style.cssText = 'color:var(--text-link);text-decoration:none;font-weight:600;';
    bar.appendChild(go);

    var spacer = document.createElement('span');
    spacer.style.flex = '1';
    bar.appendChild(spacer);

    var close = document.createElement('button');
    close.type = 'button';
    close.id = 'v2-entry-dismiss';
    close.className = 'btn btn-ghost';
    close.textContent = '不再提示';
    close.style.cssText = 'font-size:12px;';
    close.addEventListener('click', function () {
      dismiss();
      if (bar.parentNode) { bar.parentNode.removeChild(bar); }
    });
    bar.appendChild(close);

    return bar;
  }

  /** mount 在 before 元素前插入提示条（已关闭/无 before 时为空操作）。 */
  function mount(before) {
    if (dismissed() || !before || !before.parentNode) { return null; }
    var bar = build();
    before.parentNode.insertBefore(bar, before);
    return bar;
  }

  /**
   * autoMount 在旧页 DOM 就绪后把提示条插到静态入口链接**之前**，并隐藏该静态链接
   * （避免同一条信息出现两次）。无 JS 时静态链接仍在 ⇒ 功能不丢。
   *
   * 为什么自挂载而不是页内内联脚本：`/ui/` 的 CSP 是 `script-src 'self'`，
   * **内联脚本会被直接拦掉**（实测控制台报 CSP violation，提示条不出现）。
   */
  function autoMount() {
    var staticLink = document.getElementById('v2-entry-link');
    if (!staticLink || !staticLink.parentNode) { return null; }
    var bar = mount(staticLink);
    if (bar) { staticLink.style.display = 'none'; }
    return bar;
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', autoMount);
  } else {
    autoMount();
  }

  window.v2LegacyHint = { mount: mount, build: build, autoMount: autoMount, KEY: KEY };
})();
