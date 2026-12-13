// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// **工具层的唯一装配点**（`v2util`）。
//
// 为什么需要（2026-11-30 用户明示纪律）：
//   通用工具之间直接互相 `window.v2xxx` 引用，会形成网状依赖：
//
//	copy.js    → window.v2toast、window.v2err         （2 个工具）
//	confirm.js → window.v2err、window.v2focusTrap     （2 个工具）
//
//   后果：① 加载顺序变成隐式契约（谁先谁后错了就炸）；② 工具 A 因为用了一次 toast
//   就把整个 toast 模块拖进来；③ 单个工具无法在 node 里独立测试（要 mock 一堆全局）。
//
// 纪律（本仓约定，门禁 `util-layer.test.js` 守）：
//   - **L0 纯函数工具**（banner / inflight / latest / paging / poll-gate / error-text）：零依赖，
//     不读任何 `window.v2*`；
//   - **L1 组合工具**（toast / copy / confirm）：不得直接引用其它工具的全局，
//     一律经 `v2util.dep('名字')` 取；取不到就**降级**（不抛错、不崩）。
//
// 装配在 `shell.js` 启动时一次完成：
//
//	v2util.configure({ toast: window.v2toast, err: window.v2err, focusTrap: window.v2focusTrap });
//
// 未装配时 `dep()` 回落到同名全局（兼容旧加载顺序），因此单独打开某个工具也能工作。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2util = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** 已配置的依赖（名字 → 实现）。 */
  var deps = Object.create(null);

  /** 未显式配置时的回落全局名（兼容"没走 configure"的旧路径）。 */
  var LEGACY = {
    toast: 'v2toast',
    err: 'v2err',
    focusTrap: 'v2focusTrap',
    banner: 'v2banner',
    inflight: 'v2inflight'
  };

  /**
   * 装配依赖（可多次调用，后者覆盖前者）。
   * @param {Object<string, *>} map 名字 → 实现
   */
  function configure(map) {
    var m = map || {};
    Object.keys(m).forEach(function (k) {
      if (m[k]) { deps[k] = m[k]; }
    });
  }

  /**
   * 取当前全局对象（**调用时**解析，不是模块求值时）。
   *
   * 为什么：模块求值时 `root` 可能是 `{}`（node 下 `this`）或 `window`，一旦捕获就固定；
   * 而测试/工具需要在其后才挂全局。延后解析才能既支持浏览器又支持 node 单测。
   */
  function globals() {
    if (typeof window !== 'undefined' && window) { return window; }
    if (typeof globalThis !== 'undefined' && globalThis) { return globalThis; }
    return null;
  }

  /**
   * 取一个依赖。
   *
   * @param {string} name 依赖名（见 LEGACY 表）
   * @returns {*} 实现在则返回；否则返回 `null`（调用方必须能降级）
   */
  function dep(name) {
    if (deps[name]) { return deps[name]; }
    var g = globals();
    if (!g) { return null; }
    var legacy = LEGACY[name];
    return legacy && g[legacy] ? g[legacy] : null;
  }

  /** 依赖是否已就绪（用于测试与诊断）。 */
  function has(name) { return !!dep(name); }

  /** 清空配置（测试用；生产不应调用）。 */
  function reset() { deps = Object.create(null); }

  return { configure: configure, dep: dep, has: has, reset: reset, LEGACY: LEGACY };
});
