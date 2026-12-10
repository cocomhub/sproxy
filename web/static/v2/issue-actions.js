// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 事项卡片「下一步动作」清单（纯函数，唯一实现）。
//
// 为什么需要（2026-11-28 体验审计 S2）：事项页把「发生了什么」说清楚了（kind/path/detail/
// 尝试次数/状态），但**没有"我该点哪"** —— 失败条目里只有一个「解决」按钮，重试/打包/预览
// 这些真正的下一步要么藏在别页、要么要自己拼参数。
//
// 设计原则（与概览「下一步」一致）：
//   1. **每个动作必须可执行**：带 id（调用方映射到具体 handler），不产出装饰按钮；
//   2. **按事项状态给**：已解决/已忽略 ⇒ 不给重试类动作（避免误操作）；
//   3. **服务端判据优先**：`retryable=false` 表示引擎无法自主决策 ⇒ 不给「重试」，只留人工处置；
//   4. **不猜数据**：需要 task id 的动作（打包/预览）在拿不到 id 时**不出现**，
//      而不是出现后点击报错。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2issueActions = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /** 从事项 detail 里取任务 ID（服务端登记约定：`task=<id>`）。 */
  function taskIDOf(it) {
    var m = /task=([^\s；;]+)/.exec(String((it && it.detail) || ''));
    return m ? m[1] : '';
  }

  /** 已终结的事项不再给重试/处置动作。 */
  function isTerminal(status) {
    return status === 'resolved' || status === 'ignored';
  }

  /**
   * actionsFor 返回该事项可用的动作（顺序即展示顺序）。
   *
   * @param {object} it 事项（服务端 items[] 的元素）
   * @returns {{id:string,label:string,hint:string,danger?:boolean}[]}
   */
  function actionsFor(it) {
    var item = it || {};
    if (isTerminal(item.status)) { return []; }

    var out = [];
    var taskID = taskIDOf(item);
    var cloudish = item.kind === 'cloud_download_failed';

    // ① 重试类：只有 retryable 为真才给（false = 引擎判定"重试也不会好"，比如内容不一致/磁盘满）。
    //    事项接口在旧版本可能没有 retryable 字段 ⇒ 缺省按 true（保持既有可重试语义）。
    var retryable = item.retryable !== false;
    if (retryable) {
      if (cloudish) {
        out.push({ id: 'retry', label: '重试下载', hint: '按转存目标或原始链接重新下载' });
      } else {
        out.push({ id: 'retry', label: '重试', hint: '让引擎再试一次' });
      }
    }

    // ② 产物类动作：只有云任务且**有 task id** 才给（否则点了必然报错）。
    if (cloudish && taskID) {
      out.push({ id: 'archive', label: '打包已完成', hint: '把已完成的产物归档为压缩包（允许部分）' });
      out.push({ id: 'preview', label: '预览已完成', hint: '在预览器中打开已完成文件' });
    }

    // ③ 排查类：始终给（诊断信息是人工接入的主要依据）。
    out.push({ id: 'copy-diagnostic', label: '复制诊断', hint: '复制类型/路径/说明/尝试次数，粘贴给同事或工单' });

    // ④ 人工处置：始终给（这是闭环的最后一环，记录说明供审计）。
    out.push({ id: 'resolve', label: '标记解决', hint: '填写处置说明后关闭该事项（写入审计）', danger: true });

    return out;
  }

  /**
   * diagnosticText 生成可粘贴的诊断文本（复制诊断按钮用）。
   * @param {object} it
   * @returns {string}
   */
  /** clip 截断长文本并标注（粘贴到工单/聊天的输入框通常有长度上限）。 */
  function clip(v, n) {
    var t = String(v == null ? '' : v);
    if (t.length <= n) { return t; }
    return t.slice(0, n) + '…（已截断）';
  }

  /** 诊断文本的总体上限：超过就整段截断，避免粘贴时被输入框截半。 */
  var DIAG_MAX = 1600;

  /** L 翻译诊断文本里的字段标签（zh 恒等；en 用词典；未装载 i18n 时原样）。 */
  function L(t) {
    var I = (typeof window !== 'undefined') ? window.v2i18n : null;
    return (I && I.tp) ? I.tp(t) : t;
  }

  function diagnosticText(it) {
    var item = it || {};
    var labels = (typeof window !== 'undefined') ? window.v2issueLabels : null;
    var kindLabel = (labels && labels.kind) ? labels.kind(item.kind) : '';
    var statusLabel = (labels && labels.status) ? labels.status(item.status) : '';
    var lines = [];
    // **一行摘要**：中文标签 + 原始枚举（工单/日志里能 grep 到 kind/status）。
    var headParts = [];
    if (kindLabel) { headParts.push(kindLabel + (item.kind ? '（' + item.kind + '）' : '')); }
    else if (item.kind) { headParts.push(String(item.kind)); }
    if (item.status) { headParts.push((statusLabel ? statusLabel + '（' + item.status + '）' : item.status)); }
    lines.push(L('事项') + ': ' + headParts.join(' · '));
    if (item.id) { lines.push('ID: ' + item.id); }
    if (item.volume) { lines.push(L('卷') + ': ' + item.volume); }
    if (item.path) { lines.push(L('路径') + ': ' + clip(item.path, 160)); }
    // 错误文本只出现**一次**（此前 detail 在「用户可见/技术原文/说明」重复三遍，粘贴出来上千字）。
    var err = clip(item.last_error || item.detail || '', 200);
    if (err) { lines.push(L('错误') + ': ' + err); }
    var task = taskIDOf(item);
    if (task) { lines.push(L('任务') + ': ' + task); }
    lines.push(L('尝试') + ': ' + L('{{n}} 次').replace('{{n}}', String(Number(item.attempts) || 0)));
    if (Number(item.occurrences) > 1) { lines.push(L('重复发现') + ': ' + L('{{n}} 次').replace('{{n}}', String(item.occurrences))); }
    if (item.first_seen) { lines.push(L('首次发现') + ': ' + item.first_seen); }
    if (item.next_retry_at) { lines.push(L('下次重试') + ': ' + item.next_retry_at); }
    else if (item.retryable === false) { lines.push(L('自动重试: 不会（需人工处理）')); }
    if (item.last_seen) { lines.push(L('最近') + ': ' + item.last_seen); }
    if (item.resolved_at) { lines.push(L('解决于') + ': ' + item.resolved_at); }
    if (item.resolution) { lines.push(L('处置说明') + ': ' + clip(item.resolution, 200)); }
    if (item.source) { lines.push(L('来源') + ': ' + item.source); }
    lines.push(L('位置') + ': ' + ((typeof window !== 'undefined' && window.location) ? (window.location.hash || window.location.pathname) : '#/console/issues'));
    lines.push(L('时间') + ': ' + new Date().toISOString());
    return clip(lines.join(String.fromCharCode(10)), DIAG_MAX);
  }

  return {
    actionsFor: actionsFor,
    diagnosticText: diagnosticText,
    taskIDOf: taskIDOf,
    isTerminal: isTerminal,
  };
});
