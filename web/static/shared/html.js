/**
 * Copyright 2026 The Cocomhub Authors. All rights reserved.
 * SPDX-License-Identifier: Apache-2.0
 */

/*
 * html.js —— HTML 转义的**唯一实现**（旧版页面与 v2 共用）。
 *
 * 背景（2026-12-13 收敛审计）：`escHtml` 在旧版页面里有 **8 份**实现，且分成两种语义 ——
 * 4 份转义 5 个字符（`& < > " '`），另外 4 份**漏了单引号**。后者在「属性用单引号包裹」的
 * 模板里会造成注入（`title='${escHtml(userInput)}'`）。同一语义两种语义 + 8 份副本 =
 * 一处修了另 7 处仍漏。
 *
 * 约定：
 *  - 需要往 HTML 里拼**任意文本**（用户数据/服务端文案）时，一律用它；
 *  - 只做最小转义（5 个字符），不转 `\``（模板字符串里由调用方负责）；
 *  - 纯函数、无依赖，可在 node 里 require（`module.exports`）。
 */
(function (root, factory) {
  'use strict';
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.sharedHtml = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /** esc 转义 `& < > " '`（顺序要紧：`&` 必须最先）。 */
  function esc(s) {
    return String(s == null ? '' : s)
      .replaceAll('&', '&amp;')
      .replaceAll('<', '&lt;')
      .replaceAll('>', '&gt;')
      .replaceAll('"', '&quot;')
      .replaceAll("'", '&#39;');
  }

  return { esc: esc };
});
