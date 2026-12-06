// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// issues.js WebUI「待处理事项」渲染纯函数（用户裁定 2026-11-10：启动发现的残留/失败必须能被人工看到）。
// 服务端：GET /api/issues（列表 + stats）、GET /api/issues/detail?id=、POST /api/issues/resolve?id=&note=、
// POST /api/issues/scan。纯函数可 node --test，不依赖 DOM。

'use strict';

// 状态 → 中文标签（与 pkg/server/issues 的 Status 取值对齐）。
const ISSUE_STATUS_LABELS = {
  open: '待处理',
  retrying: '重试中',
  needs_human: '需人工接入',
  resolved: '已解决',
};

// 状态 → 颜色（needs_human 必须最醒目：这正是"必须能人工感知"的那一类）。
const ISSUE_STATUS_COLORS = {
  open: 'var(--text-secondary)',
  retrying: '#b8860b',
  needs_human: '#c0392b',
  resolved: 'var(--text-muted)',
};

function issueStatusLabel(status) {
  return ISSUE_STATUS_LABELS[status] || status || '-';
}

function issueStatusColor(status) {
  return ISSUE_STATUS_COLORS[status] || 'var(--text-primary)';
}

// issuesStatsHtml(stats) → 状态汇总条（未解决优先展示）。
function issuesStatsHtml(stats) {
  const s = stats || {};
  const order = ['needs_human', 'open', 'retrying', 'resolved'];
  const parts = order.map(function (k) {
    const n = s[k] || 0;
    return '<span style="margin-right:14px;color:' + issueStatusColor(k) + ';">' +
      issuesEscHtml(issueStatusLabel(k)) + '：<b>' + n + '</b></span>';
  });
  const total = order.reduce(function (a, k) { return a + (s[k] || 0); }, 0);
  if (total === 0) {
    return '<div style="font-size:13px;color:var(--text-muted);">暂无待处理事项（存储审查未发现差异）</div>';
  }
  return '<div style="font-size:13px;">' + parts.join('') + '</div>';
}

// ISSUE_KIND_LABELS 事项类型中文标签（与服务端 issues.Kind* 对齐；未知类型原样显示）。
const ISSUE_KIND_LABELS = {
  dir_meta_ambiguous: '目录 meta 歧义',
  dir_meta_cleanup_failed: '目录 meta 清理失败',
  container_not_indexed: '容器未索引',
  upload_failed: '上传/转存失败',
  blob_md5_unconverged: 'md5 未收敛',
  blob_pending_verify: '待复核块',
  blob_read_failed: '文件不可读（需重传）',
  volume_meta_undecryptable: '卷密钥/密文异常（整卷不可读）',
  dir_container_duplicate: '目录重复容器（数据未挂载）',
  blob_chunk_missing: '文件分块缺失（需重传）',
  cloud_download_failed: '云端下载失败',
  other: '其它',
};

// issueKindLabel 类型 → 中文（未知原样返回，绝不吞掉信息）。
function issueKindLabel(kind) {
  return ISSUE_KIND_LABELS[kind] || kind || '-';
}

// issueKindOptions 返回类型下拉选项（按已知类型固定顺序，未知类型由调用方追加）。
function issueKindOptions() {
  return Object.keys(ISSUE_KIND_LABELS);
}

// issuesFiltersHtml(cur) → 筛选控件（状态/卷/仅未解决）。cur = {status, volume, unresolved}
function issuesFiltersHtml(cur) {
  const c = cur || {};
  const opts = ['', 'needs_human', 'open', 'retrying', 'resolved'].map(function (v) {
    const sel = (c.status || '') === v ? ' selected' : '';
    const label = v === '' ? '全部状态' : issueStatusLabel(v);
    return '<option value="' + issuesEscHtml(v) + '"' + sel + '>' + issuesEscHtml(label) + '</option>';
  }).join('');
  const checked = c.unresolved ? ' checked' : '';
  return '<div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin:8px 0;">' +
    '<select id="issues-status" style="padding:5px 8px;font-size:12px;">' + opts + '</select>' +
    '<input id="issues-volume" placeholder="卷名（可选）" value="' + issuesEscHtml(c.volume || '') + '" style="padding:5px 8px;font-size:12px;">' +
    '<label style="font-size:12px;">类型 <select id="issues-kind"><option value="">全部</option>' +
    issueKindOptions().map(function (k) {
      return '<option value="' + issuesEscHtml(k) + '"' + (c.kind === k ? ' selected' : '') + '>' +
        issuesEscHtml(issueKindLabel(k)) + '</option>';
    }).join('') + '</select></label>' +
    '<label style="font-size:12px;"><input type="checkbox" id="issues-unresolved"' + checked + '> 只看未解决</label>' +
    '<button type="button" id="issues-export" class="btn btn-sm">导出CSV</button>' +
    '<button type="button" id="issues-refresh-btn" class="btn btn-sm">刷新</button>' +
    '<button type="button" id="issues-scan-btn" class="btn btn-sm btn-primary">立即审查存储</button>' +
    '<span id="issues-msg" style="font-size:12px;color:var(--text-muted);"></span></div>';
}

// issuesListHtml(data) → 事项列表表格（每行可展开详情 + 人工解决按钮）。
// data = {total, stats, items:[Item]}
function issuesListHtml(data) {
  const items = (data && data.items) || [];
  if (items.length === 0) {
    return '<div class="empty-msg">未发现待处理事项</div>';
  }
  const rows = items.map(function (it) {
    const retry = it.retryable ? '可自动重试' : '需人工决策';
    return '<tr>' +
      '<td style="padding:6px 8px;color:' + issueStatusColor(it.status) + ';white-space:nowrap;">' +
      issuesEscHtml(issueStatusLabel(it.status)) + '</td>' +
      '<td style="padding:6px 8px;font-size:12px;" title="' + issuesEscHtml(it.kind) + '">' +
      issuesEscHtml(issueKindLabel(it.kind)) + '</td>' +
      '<td style="padding:6px 8px;text-align:center;"><input type="checkbox" class="issues-pick" ' +
      'data-id="' + issuesEscHtml(it.id) + '" data-kind="' + issuesEscHtml(it.kind) + '" ' +
      'data-volume="' + issuesEscHtml(it.volume) + '" data-path="' + issuesEscHtml(it.path) + '"></td>' +
      '<td style="padding:6px 8px;">' + issuesEscHtml(it.volume) + '</td>' +
      '<td style="padding:6px 8px;font-family:monospace;font-size:12px;word-break:break-all;">' + issuesEscHtml(it.path) + '</td>' +
      '<td style="padding:6px 8px;font-size:12px;color:var(--text-secondary);">' + issuesEscHtml(retry) +
      (it.attempts ? '（已试 ' + it.attempts + ' 次）' : '') + '</td>' +
      '<td style="padding:6px 8px;font-size:12px;">' + issuesEscHtml(it.detail) +
      (it.last_error ? '<div style="color:#c0392b;">最近失败：' + issuesEscHtml(it.last_error) + '</div>' : '') + '</td>' +
      '<td style="padding:6px 8px;white-space:nowrap;">' +
      '<button type="button" class="btn btn-sm issues-detail-btn" data-id="' + issuesEscHtml(it.id) + '">详情</button>' +
      '<button type="button" class="btn btn-sm issues-resolve-btn" data-id="' + issuesEscHtml(it.id) + '">标记已解决</button>' +
      (it.kind === 'cloud_download_failed'
        ? '<button type="button" class="btn btn-sm issues-retry-dl-btn" data-volume="' + issuesEscHtml(it.volume) +
          '" data-path="' + issuesEscHtml(it.path) + '" style="margin-left:6px;">重试下载</button>'
        : '') +
      '</td></tr>';
  }).join('');
  return '<div style="margin-bottom:6px;font-size:12px;">' +
    '<label><input type="checkbox" id="issues-pick-all"> 全选</label>' +
    '<button type="button" class="btn btn-sm" id="issues-batch-retry" style="margin-left:8px;">批量重试下载</button>' +
    '<button type="button" class="btn btn-sm" id="issues-batch-resolve" style="margin-left:6px;">批量标记已解决</button>' +
    '<span id="issues-batch-msg" style="margin-left:10px;color:var(--text-muted);"></span>' +
    '</div>' +
    '<table style="width:100%;border-collapse:collapse;font-size:13px;"><thead><tr style="background:var(--bg-hover);">' +
    '<th style="padding:6px 8px;width:24px;"></th>' +
    '<th style="padding:6px 8px;text-align:left;">状态</th>' +
    '<th style="padding:6px 8px;text-align:left;">类型</th>' +
    '<th style="padding:6px 8px;text-align:left;">卷</th>' +
    '<th style="padding:6px 8px;text-align:left;">位置</th>' +
    '<th style="padding:6px 8px;text-align:left;">重试</th>' +
    '<th style="padding:6px 8px;text-align:left;">详细原因（人工判断依据）</th>' +
    '<th style="padding:6px 8px;text-align:left;">操作</th></tr></thead><tbody>' + rows + '</tbody></table>';
}

// issuesPanelHtml(data) → 完整面板（汇总 + 筛选 + 列表）。
function issuesPanelHtml(data, filters) {
  return issuesStatsHtml(data && data.stats) + issuesFiltersHtml(filters) + issuesListHtml(data);
}

// issuesDetailHtml(item) → 单条详情（含解决记录，供人工核对历史上怎么处理的）。
function issuesDetailHtml(item) {
  if (!item) {
    return '<div class="empty-msg">未找到该事项</div>';
  }
  const row = function (k, v) {
    return '<div style="margin:4px 0;"><span style="color:var(--text-muted);">' + issuesEscHtml(k) + '：</span>' + issuesEscHtml(v) + '</div>';
  };
  return '<div style="font-size:13px;">' +
    row('ID', item.id) + row('状态', issueStatusLabel(item.status)) + row('类型', item.kind) +
    row('卷', item.volume) + row('位置', item.path) + row('来源', item.source) +
    row('详细原因', item.detail) + row('最近失败', item.last_error || '-') +
    row('重试次数', String(item.attempts || 0)) + row('出现次数', String(item.occurrences || 0)) +
    row('解决说明', item.resolution || '-') + '</div>';
}

// issuesResolveBody(note) → 人工解决请求（服务端要求 note 必填：写明处置方式，供审计）。
// issuesCloudRetryPayload 由事项的（卷, 路径）构造云端下载重试请求体（2026-11-22）。
// 与服务端 POST /api/cloud/tasks/retry 的 transfer_volume + transfer_path 精确匹配约定一致。
function issuesCloudRetryPayload(volume, path) {
  return { transfer_volume: String(volume || ''), transfer_path: String(path || ''), force: true };
}

// issuesCSVField 按 RFC4180 转义单元格（含逗号/引号/换行 ⇒ 用双引号包裹并翻倍内部引号）。
function issuesCSVField(v) {
  // 唯一实现在 `shared/csv.js`（含**公式注入**防护：路径/文件名里的 `=cmd|...` 导出后用
  // Excel 打开会执行）。未加载时回落到本地实现，但**同样**做公式防护，绝不裸插。
  if (typeof window !== 'undefined' && window.sharedCsv) {
    return window.sharedCsv.cell(v);
  }
  let str = String(v === undefined || v === null ? '' : v);
  const first = str.charAt(0);
  if (first === '=' || first === '+' || first === '-' || first === '@' ||
      first === String.fromCharCode(9) || first === String.fromCharCode(13)) { str = "'" + str; }
  const needsQuote = str.indexOf(',') >= 0 || str.indexOf('"') >= 0 ||
    str.indexOf(String.fromCharCode(10)) >= 0 || str.indexOf(String.fromCharCode(13)) >= 0;
  if (needsQuote) return '"' + str.replace(/"/g, '""') + '"';
  return str;
}

// issuesExportCSV 导出事项清单为 CSV（默认导出于"当前筛选结果"，便于 Excel 打开/工单留档）。
function issuesExportCSV(items) {
  const head = ['id', 'kind', 'kind_label', 'status', 'volume', 'path', 'attempts', 'occurrences',
    'retryable', 'first_seen', 'last_seen', 'next_retry_at', 'last_error', 'resolution'];
  const rows = (Array.isArray(items) ? items : []).map(function (it) {
    return [
      it.id, it.kind, issueKindLabel(it.kind), it.status, it.volume, it.path,
      it.attempts || 0, it.occurrences || 0, it.retryable ? 'yes' : 'no',
      it.first_seen, it.last_seen, it.next_retry_at, it.last_error, it.resolution,
    ].map(issuesCSVField).join(',');
  });
  return head.join(',') + String.fromCharCode(10) + rows.join(String.fromCharCode(10)) +
    (rows.length ? String.fromCharCode(10) : '');
}

// issuesRowDetailHtml 渲染单行详情（展开用）：时间线/重试计划/解决说明——均为服务端已有字段。
// 为什么（2026-11-22）：列表只给摘要，排障需要"首次/最近出现、自动重试次数与下次时间、人工解决说明"。
function issuesRowDetailHtml(it) {
  if (!it) return '';
  const rows = [
    ['首次发现', it.first_seen || '-'],
    ['最近出现', it.last_seen || '-'],
    ['出现次数', String(it.occurrences || 0)],
    ['自动重试', (it.attempts || 0) + ' 次' + (it.next_retry_at ? '（下次 ' + it.next_retry_at + '）' : '')],
    ['可自动重试', it.retryable ? '是' : '否（需人工）'],
    ['最近失败', it.last_error || '-'],
    ['解决时间', it.resolved_at || '-'],
    ['解决说明', it.resolution || '-'],
    ['详细说明', it.detail || '-'],
  ];
  let html = '<tr class="issues-detail" data-detail-for="' + issuesEscHtml(it.id) + '"><td colspan="8" ' +
    'style="background:rgba(127,127,127,.06);padding:10px 12px;"><table style="font-size:12px;">';
  rows.forEach(function (r) {
    html += '<tr><td style="color:var(--text-muted);padding:2px 12px 2px 0;white-space:nowrap;">' +
      issuesEscHtml(r[0]) + '</td><td style="padding:2px 0;word-break:break-all;">' + issuesEscHtml(r[1]) + '</td></tr>';
  });
  return html + '</table></td></tr>';
}

// issuesBatchRetryPayloads 由勾选项（含 kind/volume/path）生成云端下载重试请求体列表。
// 只保留 `cloud_download_failed` 且（卷,路径）齐全的项——其余无法精确定位，跳过而非误试。
function issuesBatchRetryPayloads(picked) {
  return (Array.isArray(picked) ? picked : []).filter(function (p) {
    return p && p.kind === 'cloud_download_failed' && p.volume && p.path;
  }).map(function (p) {
    return issuesCloudRetryPayload(p.volume, p.path);
  });
}

function issuesResolveQuery(id, note) {
  return '/api/issues/resolve?id=' + encodeURIComponent(id || '') + '&note=' + encodeURIComponent(note || '');
}

// issuesListQuery(filters) → 列表请求 URL（筛选为空时不带参数）。
function issuesListQuery(filters) {
  const f = filters || {};
  const q = [];
  if (f.status) { q.push('status=' + encodeURIComponent(f.status)); }
  if (f.volume) { q.push('volume=' + encodeURIComponent(f.volume)); }
  if (f.kind) { q.push('kind=' + encodeURIComponent(f.kind)); }
  if (f.unresolved) { q.push('unresolved=1'); }
  return '/api/issues' + (q.length ? '?' + q.join('&') : '');
}

function issuesEscHtml(s) {
  return String(s === undefined || s === null ? '' : s)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

// 浏览器全局导出（node --test 下 require 使用 module.exports）。
if (typeof module !== 'undefined' && module.exports) {
  module.exports = {
    issueStatusLabel: issueStatusLabel,
    issueStatusColor: issueStatusColor,
    issuesStatsHtml: issuesStatsHtml,
    issuesFiltersHtml: issuesFiltersHtml,
    issuesListHtml: issuesListHtml,
    issuesPanelHtml: issuesPanelHtml,
    issuesDetailHtml: issuesDetailHtml,
    issuesResolveQuery: issuesResolveQuery,
    issuesCloudRetryPayload: issuesCloudRetryPayload,
    issueKindLabel: issueKindLabel,
    issueKindOptions: issueKindOptions,
    issuesBatchRetryPayloads: issuesBatchRetryPayloads,
    issuesRowDetailHtml: issuesRowDetailHtml,
    issuesCSVField: issuesCSVField,
    issuesExportCSV: issuesExportCSV,
    issuesListQuery: issuesListQuery,
    escHtml: issuesEscHtml,
  };
}
