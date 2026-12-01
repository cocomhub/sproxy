// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// progress-grid.js —— 通用「分块进度网格」渲染（纯函数 + DOM 装配）。
//
// 数据源：`GET /api/cache/pools/{name}/file`（缓存按原始文件）与后续云下载/上传进度
// （P2 迁移）。服务端模型见 `pkg/progressgrid`：`{total,basis,covered,coverage_bp,cells[]}`，
// 每个 cell 含 `{index,offset,length,filled,state,refs[],note}`。
//
// 约定（与 web/static 其它纯函数模块一致）：
//   - classic script：浏览器挂 `window.progressGrid`，Node 经 `module.exports` 命名导出；
//   - 状态词汇唯一来源 = 服务端 `progressgrid.State`，本文件只做中文标签与颜色映射，
//     **不得**自造同义状态；
//   - 只渲染区间/状态/物理落点，**不渲染内容**。

'use strict';

(function () {
  'use strict';

  var STATES = [
    { state: 'done', label: '已完成', cls: 'pg-done' },
    { state: 'partial', label: '已完成但未填满', cls: 'pg-partial' },
    { state: 'active', label: '下载/写入中', cls: 'pg-active' },
    { state: 'pending', label: '等待（未缓存）', cls: 'pg-pending' },
    { state: 'failed', label: '失败', cls: 'pg-failed' },
    { state: 'skipped', label: '已跳过', cls: 'pg-skipped' },
    { state: 'unknown', label: '未知（未解析）', cls: 'pg-unknown' }
  ];

  function num(v) {
    var n = Number(v);
    return isFinite(n) && n > 0 ? n : 0;
  }

  /** 人类可读字节（二进制档；与缓存面板一致）。 */
  function pgBytes(n) {
    var v = num(n);
    if (v <= 0) { return '0 B'; }
    var u = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    var i = 0;
    while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
    return (i === 0 ? String(v) : v.toFixed(1)) + ' ' + u[i];
  }

  /** 状态 → 图例项（顺序稳定：已完成 → 部分 → 进行中 → 等待 → 失败 → 跳过 → 未知）。 */
  function pgLegend() {
    return STATES.map(function (s) { return { state: s.state, label: s.label, cls: s.cls }; });
  }

  /** 状态 → CSS class（未知状态回落 pending，绝不静默丢弃）。 */
  function pgStateClass(state) {
    for (var i = 0; i < STATES.length; i++) {
      if (STATES[i].state === state) { return STATES[i].cls; }
    }
    return 'pg-pending';
  }

  /** 状态 → 中文标签。 */
  function pgStateLabel(state) {
    for (var i = 0; i < STATES.length; i++) {
      if (STATES[i].state === state) { return STATES[i].label; }
    }
    return String(state || '未知');
  }

  /**
   * 计算网格布局：每行固定列数（默认 32），返回 cell 的坐标与渲染属性。
   * 纯函数（无 DOM），供 Node 单测与 DOM 渲染共用。
   */
  function pgLayout(grid, cols) {
    var g = grid || {};
    var cells = Array.isArray(g.cells) ? g.cells : [];
    var width = Math.max(1, Math.floor(num(cols) || 32));
    return {
      cols: width,
      rows: Math.ceil(cells.length / width),
      cells: cells.map(function (c, i) {
        var len = num(c.length);
        var filled = Math.min(num(c.filled), len);
        var pct = len > 0 ? Math.round(filled * 100 / len) : 0;
        return {
          index: i,
          x: i % width,
          y: Math.floor(i / width),
          state: String(c.state || 'pending'),
          cls: pgStateClass(c.state),
          pct: pct,
          title: pgCellTitle(c, pct)
        };
      })
    };
  }

  /** 单元提示文案：语义化位置（第 N 块 + 逻辑区间 + 百分比 + 物理落点）。 */
  function pgCellTitle(cell, pct) {
    var c = cell || {};
    var off = num(c.offset);
    var len = num(c.length);
    var lines = [];
    lines.push('第 ' + (num(c.index) + 1) + ' 块 · 逻辑 ' + pgBytes(off) + ' – ' + pgBytes(off + len));
    lines.push('状态：' + pgStateLabel(c.state) + ' · 已缓存 ' + pgBytes(num(c.filled)) + '/' + pgBytes(len) +
      '（' + (pct == null ? 0 : pct) + '%）');
    var refs = Array.isArray(c.refs) ? c.refs : [];
    if (refs.length > 0) {
      lines.push('物理落点（' + refs.length + '）：');
      refs.slice(0, 3).forEach(function (r) {
        lines.push('  ' + String(r.volume || '') + ':' + String(r.path || '') + '@' +
          pgBytes(num(r.offset)) + '–' + pgBytes(num(r.offset) + num(r.length)) +
          (r.kind ? ' · ' + r.kind : '') + (r.state ? ' · ' + r.state : ''));
      });
      if (refs.length > 3) { lines.push('  …共 ' + refs.length + ' 个'); }
    }
    if (c.note) { lines.push('说明：' + c.note); }
    return lines.join('\n');
  }

  /** 覆盖率文案（万分比 → 百分比，一位小数）。 */
  function pgCoverage(bp) {
    var v = num(bp);
    return (v / 100).toFixed(1) + '%';
  }

  /** 语义化文件名展示：中间省略（保留头尾），避免长路径撑破卡片。 */
  function pgShortPath(p, head, tail) {
    var s = String(p || '');
    var h = head == null ? 28 : head;
    var t = tail == null ? 22 : tail;
    if (s.length <= h + t + 1) { return s; }
    return s.slice(0, h) + '…' + s.slice(s.length - t);
  }

  /**
   * DOM 渲染：把网格画进 el（CSS grid，列数 = layout.cols）。
   * opts.onSelect(index, cell) 在点击单元时回调（调用方负责展示明细）。
   */
  function pgRender(el, grid, opts) {
    if (!el) { return null; }
    var o = opts || {};
    var layout = pgLayout(grid, o.cols);
    el.textContent = '';
    el.className = 'pg-grid';
    el.style.gridTemplateColumns = 'repeat(' + layout.cols + ', minmax(0, 1fr))';
    var cells = (grid && grid.cells) || [];
    layout.cells.forEach(function (lc) {
      var cell = cells[lc.index] || {};
      var d = document.createElement('div');
      d.className = 'pg-cell ' + lc.cls;
      d.setAttribute('role', 'gridcell');
      d.setAttribute('data-index', String(lc.index));
      d.title = lc.title;
      if (lc.pct > 0 && lc.pct < 100) {
        var fill = document.createElement('i');
        fill.className = 'pg-fill';
        fill.style.height = lc.pct + '%';
        d.appendChild(fill);
      }
      if (typeof o.onSelect === 'function') {
        d.addEventListener('click', function () { o.onSelect(lc.index, cell); });
      }
      el.appendChild(d);
    });
    return layout;
  }

  var API = {
    pgBytes: pgBytes,
    pgLegend: pgLegend,
    pgStateClass: pgStateClass,
    pgStateLabel: pgStateLabel,
    pgLayout: pgLayout,
    pgCellTitle: pgCellTitle,
    pgCoverage: pgCoverage,
    pgShortPath: pgShortPath,
    pgRender: pgRender
  };
  if (typeof globalThis !== 'undefined') { globalThis.progressGrid = API; }
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = API;
    module.exports.pgBytes = pgBytes;
    module.exports.pgLegend = pgLegend;
    module.exports.pgStateClass = pgStateClass;
    module.exports.pgStateLabel = pgStateLabel;
    module.exports.pgLayout = pgLayout;
    module.exports.pgCellTitle = pgCellTitle;
    module.exports.pgCoverage = pgCoverage;
    module.exports.pgShortPath = pgShortPath;
    module.exports.pgRender = pgRender;
  }
})();
