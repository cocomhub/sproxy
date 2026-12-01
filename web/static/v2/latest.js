// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 列表加载的**最新请求胜出**（唯一实现，`v2latest`）。
//
// 动机（2026-11-30 体验审计）：所有列表视图（文件 / 传输 / 回收站 / 卷 / 审计 / 事项…）都是
// 裸发请求 + 直接渲染，**没有序号/令牌**。于是：
//
//	用户点「卷 A」→ 点「卷 B」→ 卷 B 先回、卷 A 后回
//	⇒ 屏幕上显示的是 A 的内容，而切换器写着 B（错配，且没有任何提示）
//
// 慢网络/大目录下这很常见。同类问题也会发生在搜索输入、排序切换、目录导航上。
//
// 用法：
//   var t = v2latest.track('files');          // 按**逻辑通道**取令牌（同一通道内的请求互斥）
//   api.json('GET', url).then(function (b) {
//     if (t.stale()) { return; }              // 同通道内有更新的请求 ⇒ 丢弃这次结果
//     render(b);
//   });
//
// ★ 必须**按通道**而不是全局计数（实测踩到）：传输页会**并发**发三个请求
// （云任务 / 任务组 / 同步任务），全局计数器让后发的令牌把先发的打成 stale ⇒
// 任务列表永远被丢弃、页面永远空。通道之间互不影响才是正确语义。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2latest = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** 通道名 → 当前序号（各通道独立计数）。 */
  var seqs = Object.create(null);

  /**
   * 取某个逻辑通道的新令牌。
   *
   * @param {string} [key] 通道名（默认 'default'；同一通道内的请求互相取代）
   * @returns {{key:string, seq:number, current:function():boolean, stale:function():boolean}}
   */
  function track(key) {
    var k = String(key || 'default');
    seqs[k] = (seqs[k] || 0) + 1;
    var mine = seqs[k];
    return {
      key: k,
      seq: mine,
      /** 我是否仍是该通道最新一次请求（是 ⇒ 可以渲染）。 */
      current: function () { return mine === seqs[k]; },
      /** 我是否已被同通道更新的请求取代（是 ⇒ 丢弃结果）。 */
      stale: function () { return mine !== seqs[k]; }
    };
  }

  /** 重置（测试用；生产不应调用）。不传 key ⇒ 清空全部通道。 */
  function reset(key) {
    if (key === undefined) { seqs = Object.create(null); return; }
    delete seqs[String(key)];
  }

  /** 兼容旧名（`latest()` → 默认通道）；新代码请用 `track('通道名')`。 */
  function latest() { return track('default'); }

  return { latest: latest, track: track, reset: reset };
});
