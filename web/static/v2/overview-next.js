// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 概览页「下一步」建议（纯函数，唯一实现）。
//
// 为什么需要（2026-11-28 体验审计实测）：概览页在**空数据集**（= 新装用户第一印象）上
// 有 **0 个可操作入口** —— 5 个 KPI + 存储水位 + 卷表全是只读。用户打开"控制台"后无路可走，
// 只能自己翻导航找事做。产品方案 A1 的落点就是"按当前状态给出下一步该做什么"。
//
// 设计原则：
//   1. **建议必须可执行**：每条都有 target（可导航到的位置），不产出"只是描述"的条目；
//   2. **按状态排序**（越紧急越前）：失败任务 / 待处理事项 → 空状态引导 → 常规入口；
//   3. **有上限**（默认 3 条）：建议太多等于没有建议；
//   4. **绝不编造**：只有从真实数据推出的事项才出现（如 files==0 才给"上传第一个文件"）。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2next = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /**
   * normalizeState 把外部输入归一为稳定形状（缺字段一律按 0 / false，不抛错）。
   * @param {object} raw
   */
  function normalizeState(raw) {
    var s = raw || {};
    var n = function (v) { var x = Number(v); return isFinite(x) && x > 0 ? x : 0; };
    return {
      volumes: n(s.volumes),
      files: n(s.files),
      failedTasks: n(s.failedTasks),
      issues: n(s.issues),
      shares: n(s.shares),
      trash: n(s.trash),
    };
  }

  /**
   * candidates 按优先级返回全部候选建议（未截断；便于测试与"为什么没出现"的排查）。
   * @param {object} rawState
   * @returns {{kind:string,label:string,hint:string,target:string}[]}
   */
  function candidates(rawState) {
    var s = normalizeState(rawState);
    var out = [];

    // ① 有失败任务 / 待处理事项 ⇒ 最紧急，先给「去处理」。
    if (s.failedTasks > 0) {
      out.push({
        kind: 'failed-tasks',
        label: '处理 ' + s.failedTasks + ' 个失败任务',
        hint: '重试、换源或查看失败原因',
        target: '#/console/tasks?status=failed',
      });
    }
    if (s.issues > 0) {
      out.push({
        kind: 'issues',
        label: '查看 ' + s.issues + ' 个待处理事项',
        hint: '存储审查与上传异常会登记在这里',
        target: '#/console/issues',
      });
    }

    // ② 空状态引导：没有卷 / 没有文件是"卡住"的状态，必须给下一步。
    if (s.volumes === 0) {
      out.push({
        kind: 'create-volume',
        label: '创建第一个卷',
        hint: '卷是存储的落点；上传前至少需要一个',
        target: '#/console/volumes',
      });
    }
    if (s.files === 0) {
      out.push({
        kind: 'upload-first-file',
        label: '上传第一个文件',
        hint: '拖拽到窗口任意位置也可以上传',
        target: '#/files',
      });
    }

    // ③ 常规可用入口：新装（还没有文件）时最有价值的两件事。
    if (s.files === 0 || s.shares === 0) {
      out.push({
        kind: 'connect-client',
        label: '用 sclient 接入',
        hint: '命令行 / 脚本上传下载（也可用 WebDAV、S3）',
        target: '#/console/access',
      });
    }
    out.push({
      kind: 'run-verify',
      label: '运行一次存储巡检',
      hint: '核对 meta 与分块，确认数据健康',
      target: '#/console/verify',
    });

    // ④ 收尾类：有内容才提示清理 / 分享。
    if (s.trash > 0) {
      out.push({
        kind: 'empty-trash',
        label: '清理回收站 ' + s.trash + ' 项',
        hint: '释放空间；删除不可恢复',
        target: '#/trash',
      });
    }
    if (s.files > 0 && s.shares === 0) {
      out.push({
        kind: 'share-file',
        label: '分享一个文件',
        hint: '生成带口令/有效期的链接',
        target: '#/files',
      });
    }
    return out;
  }

  /**
   * nextSteps 返回**至多 limit 条**建议（默认 3）。
   * @param {object} rawState
   * @param {number} [limit]
   */
  function nextSteps(rawState, limit) {
    var max = Number(limit);
    if (!isFinite(max) || max <= 0) { max = 3; }
    return candidates(rawState).slice(0, max);
  }

  return { nextSteps: nextSteps, candidates: candidates, normalizeState: normalizeState };
});
