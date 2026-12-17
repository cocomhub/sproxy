// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

/**
 * vol-hints.js —— 用户卷「不可用」原因的**统一解读**（老 UI 与 v2 控制台共用）。
 *
 * 为什么抽成共享模块（2026-12-05）：服务端 `state`/`reason`（`GET /api/volumes/user`）是内部术语
 * （如 `enclosure: 同一源路径被多个封装卷声明: baidu 与 vault 同时声明 "mydisk:s"`），两个 UI
 * 都需要把它翻成「怎么做」。若各写一份，措辞会漂移 —— 本仓已有多次「同语义两实现」的教训。
 *
 * 约定：**未匹配的原因返回空串**（不编造建议）；调用方用原文做 `title` 兜底。
 */
(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
    return;
  }
  root.volHints = factory();
})(typeof self !== 'undefined' ? self : this, function () {
  // NL 用常量拼接：本文件是 classic script（浏览器）且被 Node 测试 require，
  // 直接写字面量换行会让语法错误（历史上踩过一次）。
  var NL = '\n';

  /** disabledVolumeTip 把服务端原因映射成可操作建议（未知原因 ⇒ 空串）。 */
  function disabledVolumeTip(reason) {
    var r = String(reason == null ? '' : reason);
    if (!r) { return ''; }
    // 修复路径统一说明（2026-12-05）：用户卷**没有 PUT 更新接口**（只有 POST/GET/DELETE），
    // 所以「改配置」的实际操作是「删除该卷 → 用正确配置重新创建」，**即时生效、无需重启**。
    // 不写明这一点，用户改完会等重启（或以为改错了）。
    var recreate = '（删除后重新创建即可即时生效，无需重启）';
    if (r.indexOf('同一源路径被多个封装卷声明') >= 0) {
      return '与另一个卷争用同一源目录：修改本卷的 target 或删除本卷' + recreate;
    }
    if (r.indexOf('后端构造失败') >= 0) {
      return '后端配置/凭据可能失效：修正 extra 后重建' + recreate;
    }
    if (r.indexOf('注册失败') >= 0) {
      return '与现有卷重名或已存在：改卷名后重建' + recreate;
    }
    if (r.indexOf('type=enclosure') >= 0) {
      return '该类型不可持久化：改写为 wrapper 类型 + extra.source';
    }
    return '';
  }

  /**
   * deleteUserVolumeConfirmMessage 返回删除用户卷的**准确**确认文案。
   *
   * 为什么必须统一（2026-12-05）：两个 UI 的文案都与事实不符 ——
   *   - v2 写「会一并移除卷内文件，不可恢复」⇒ **错**（服务端语义：只移除元数据/句柄，
   *     `本系统不删远端数据`；封装卷另外会解除源目录封印）；
   *   - v1 只问「确认删除用户卷 X？」⇒ 信息不足，用户无法判断会不会丢数据。
   * 两条错误方向相反（一个吓人、一个没信息），都会导致误判。
   */
  function deleteUserVolumeConfirmMessage(name) {
    var n = String(name == null ? '' : name);
    return '删除用户卷 ' + n + '？' + NL +
      '只移除本系统的卷配置与访问入口，不会删除远端/源目录中的数据。' + NL +
      '若是封装卷，源目录会解除封印（之后可被直接访问）。';
  }

  return {
    disabledVolumeTip: disabledVolumeTip,
    deleteUserVolumeConfirmMessage: deleteUserVolumeConfirmMessage,
  };
});
