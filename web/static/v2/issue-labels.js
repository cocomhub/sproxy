// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 事项枚举的中文展示（**唯一实现**，L0：零依赖，可在 node --test 下直接 require）。
//
// 为什么单独成文件：`console.js` 在 Node 下会因 `typeof document === 'undefined'` 提前
// return（浏览器视图），纯函数放进去就无法单测；而 `kind`/`status` 是**协议枚举**
// （`blob_chunk_missing`、`needs_human`…），直接显示等于把内部词汇给用户看。
//
// 与后端同步由门禁守护：`internal/archcheck/issues_kind_label_gate_test.go` 扫描
// `pkg/server/issues/issues.go` 的 Kind 常量，要求每个取值都在本文件的映射里。
'use strict';

(function () {
  // 事项类型（`pkg/server/issues` 的 Kind 白名单）。未登记的取值**原样返回**：
  // 新增 Kind 时界面立刻可见（而不是被静默吞成「其他」），并让门禁红。
  var KIND_LABELS = {
    dir_meta_ambiguous: '目录元信息冲突',
    dir_meta_cleanup_failed: '旧目录元信息删除失败',
    blob_cleanup_failed: '旧分块删除失败',
    container_not_indexed: '容器未索引',
    upload_failed: '上传失败',
    blob_md5_unconverged: '分块校验值未收敛',
    blob_pending_verify: '分块待确认',
    blob_read_failed: '分块读取失败',
    volume_meta_undecryptable: '卷元信息无法解密',
    blob_chunk_missing: '文件分块缺失',
    blob_missing_unattributed: '缺块(无法归因)',
    blob_parity_missing: '校验段(parity)缺失',
    blob_stray_meta: '残留元信息(索引外)',
    dir_container_duplicate: '目录容器重复',
    cloud_download_failed: '云端下载失败',
    other: '其他'
  };

  // 事项状态（Status 白名单；`ignored` 是 UI 侧的关闭态）。
  var STATUS_LABELS = {
    open: '待处理',
    retrying: '重试中',
    resolved: '已解决',
    needs_human: '需人工处理',
    ignored: '已忽略'
  };

  function T(k) {
    var root = (typeof window !== 'undefined') ? window : null;
    return (root && root.v2i18n && root.v2i18n.t) ? root.v2i18n.t(k) : k;
  }

  function labelOf(map, v) {
    if (!v) { return '—'; }
    var zh = map[v];
    return zh ? T(zh) : String(v);
  }

  function kind(k) { return labelOf(KIND_LABELS, k); }
  function status(s) { return labelOf(STATUS_LABELS, s); }

  if (typeof window !== 'undefined') { window.v2issueLabels = { kind: kind, status: status }; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = { kind: kind, status: status, KIND_LABELS: KIND_LABELS, STATUS_LABELS: STATUS_LABELS };
  }
})();
