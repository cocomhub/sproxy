// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// progress-grid.js —— 通用「分块进度网格」渲染（纯函数 + DOM 装配）。
//
// 数据源：`GET /api/cache/pools/{name}/file`（缓存按原始文件）与云下载/上传进度（P2 起共用）。
// 服务端模型见 `pkg/progressgrid`：`{total,basis,covered,coverage_bp,cells[]}`，
// 每个 cell 含 `{index,offset,length,filled,state,refs[],note}`。
//
// 云任务的分块数组（`CloudTask.chunks`：`{index,offset,length,phase,done,source,err}`）是另一套
// 输入形态 ⇒ 用适配函数 `pgFromChunks` 转成 Grid（**统一词汇**：pending/active/done/partial/
// failed/skipped/unknown），避免云端再写第二套渲染。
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

  /**
   * pgClipText 把长文本**中间省略**到至多 max 字符（保留头尾，便于辨认路径两端）。
   *
   * 为什么不用纯尾部省略：缓存条目路径两端**都有信息**——开头是卷/容器名，结尾是 blob 名
   * （排查重复/错位时看的正是末尾）。纯 `text-overflow: ellipsis` 只砍尾部会丢掉末尾。
   *
   * 注意：截断后**必须**能查看完整值（调用方把原文放 `title`，或提供复制）——
   * 省略只是显示手段，不能成为数据丢失。
   */
  function pgClipText(s, max) {
    var v = (s === null || s === undefined) ? '' : String(s);
    var n = Math.max(4, num(max) || 48);
    if (v.length <= n) { return v; }
    var keepTail = Math.floor((n - 1) / 2);
    var keepHead = n - 1 - keepTail;
    return v.slice(0, keepHead) + '…' + v.slice(v.length - keepTail);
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


  /**
   * pgFromChunks 把云任务的**分块状态数组**转换成统一网格模型。
   *
   * @param {Array} chunks `CloudTask.chunks`（`{index,offset,length,phase,done,source,err}`）
   * @param {{sub?:number}} [opts] sub = 每块拆成几个小格（默认按 1 MiB，上限 64 格/块）
   * @returns {{total:number,basis:number,covered:number,coverage_bp:number,cells:Array}}
   *
   * 状态语义（唯一判据 `pgChunkState`，消费者不要再推导一遍）：
   *   phase=failed ⇒ failed；phase=cancelled ⇒ skipped；
   *   格内已满 ⇒ done；格内有部分字节 ⇒ partial；
   *   **写入前沿所在格**（done 落在该格内，或 done=0 且正在下载的首格）⇒ active；
   *   其余 ⇒ pending。
   *
   * 为什么需要「前沿」概念：只看 `filled>0` 会把「同块后续尚未开始的格」也标成 active
   * （整块被渲染成一片进行中），与真实进度不符。
   */
  function pgFromChunks(chunks, opts) {
    var o = opts || {};
    var list = (Array.isArray(chunks) ? chunks : []).slice().sort(function (a, b) {
      return num(a && a.index) - num(b && b.index);
    });
    var cells = [];
    var total = 0;
    var covered = 0;
    list.forEach(function (c) {
      var len = num(c && c.length);
      var done = Math.min(num(c && c.done), len);
      var phase = String((c && c.phase) || '');
      var chunkOffset = num(c && c.offset);
      var sub = Math.max(1, Math.min(64, Math.floor(num(o.sub) || Math.ceil(len / 1048576) || 1)));
      var part = Math.max(1, Math.ceil(len / sub));
      for (var i = 0; i < sub; i += 1) {
        var off = chunkOffset + i * part;
        if (len > 0 && off >= chunkOffset + len) { break; }
        var length = Math.min(part, chunkOffset + len - off);
        var filled = Math.max(0, Math.min(done - i * part, length));
        // 前沿格：done 落在本格内（含 done=0 时正在下载的首格）。
        var frontier = done < len && off <= chunkOffset + done && chunkOffset + done < off + length;
        cells.push({
          index: cells.length,
          offset: off,
          length: length,
          filled: filled,
          // chunk/source 是本适配器的**附加投影**（Go 侧 Grid 无此字段）：供消费者按块分组，
          // 不要从 note 文本正则回解析（那是脆弱耦合）。
          chunk: num(c && c.index),
          source: String((c && c.source) || ''),
          phase: phase,
          state: pgChunkState(phase, filled, length, frontier),
          refs: [{
            volume: '', path: '', offset: off, length: length,
            state: phase || 'todo', kind: 'chunk'
          }],
          note: 'chunk #' + num(c && c.index) + (c && c.source ? ' · ' + c.source : '') +
            (c && c.err ? ' · ' + c.err : '')
        });
        total += length;
        covered += filled;
      }
    });
    return {
      total: total,
      basis: cells.length > 0 ? cells[0].length : 0,
      covered: covered,
      coverage_bp: total > 0 ? Math.round(covered * 10000 / total) : 0,
      cells: cells
    };
  }

  /**
   * pgChunkState 把 (phase, filled, length, frontier) 映射为统一状态（唯一判据）。
   *
   * frontier=true 表示「该格是当前写入位置」——它决定 active 与 pending 的分界，
   * 只有它可以是 active；同块之后尚未开始的格必须是 pending。
   */
  function pgChunkState(phase, filled, length, frontier) {
    if (phase === 'failed') { return 'failed'; }
    if (phase === 'cancelled') { return 'skipped'; }
    if (length > 0 && filled >= length) { return 'done'; }
    if (filled > 0) { return 'partial'; }
    if (frontier && phase === 'downloading') { return 'active'; }
    return 'pending';
  }


  /**
   * pgMergeSpans 合并相邻/重叠区间（输入按 offset 升序，cells 形态为 {offset,length,filled}）。
   *
   * @param {Array} cells
   * @param {boolean} cached true=取「有填充」的格；false=取「未填满」的格
   * @returns {Array<{start:number,end:number}>}
   *
   * 与 CLI 侧 `mergeGridSpans` 同一语义（两侧独立实现，但判据必须一致：
   * cached 用 filled>0、missing 用 filled<length）。
   */
  function pgMergeSpans(cells, cached) {
    var out = [];
    (Array.isArray(cells) ? cells : []).forEach(function (c) {
      var len = num(c && c.length);
      var filled = num(c && c.filled);
      if (cached && filled <= 0) { return; }
      if (!cached && filled >= len) { return; }
      var start = num(c && c.offset);
      var end = start + len;
      if (out.length > 0 && out[out.length - 1].end >= start) {
        if (end > out[out.length - 1].end) { out[out.length - 1].end = end; }
        return;
      }
      out.push({ start: start, end: end });
    });
    return out;
  }

  /**
   * pgCachedSpans 返回「已缓存的**实际字节**区间」（与 pgMergeSpans(cells,true) 的区别：
   * 后者按**整格**合并，partial 格的未填充部分也会被算成已缓存）。
   *
   * 位置优先用服务端权威 `gridSpans`；未提供时按「格内前缀已填 filled 字节」保守近似。
   * **不使用 cell.refs**：其 offset 是物理内偏移，与逻辑坐标不同坐标系。
   *
   * 为什么必须精确：生产实测一格只落 256 KiB 时，整格口径会把 604–804 MiB 报成已缓存，
   * 同时「未缓存区间」又列出 616–624 MiB ⇒ 两个列表自相矛盾，用户无法判断该不该补读。
   */
  function pgCachedSpans(cells, gridSpans) {
    // 服务端权威区间（grid.spans）优先：filled 只有字节数、refs.offset 是物理偏移，
    // 客户端无法自行还原逻辑位置（2026-12-02 生产实测）。
    var authoritative = pgAuthoritativeSpans(gridSpans);
    if (authoritative !== null) { return authoritative; }
    var spans = [];
    (Array.isArray(cells) ? cells : []).forEach(function (c) {
      var length = num(c && c.length);
      if (length <= 0) { return; }
      var filled = Math.min(num(c && c.filled), length);
      if (filled <= 0) { return; }
      // **不使用 cell.refs**：`refs[].offset` 是**物理内偏移**（服务端 `progressgrid.Ref`
      // 的语义），与逻辑坐标不是同一坐标系 ⇒ 当逻辑偏移会产生完全错误的区间（实测会算出
      // 99 MiB 的假区间）。位置精确性只能由服务端 `grid.spans` 提供；这里退化为
      // 「格前缀已填 filled 字节」的保守近似。
      spans.push({ start: num(c && c.offset), end: num(c && c.offset) + filled });
    });
    return mergeSpanList(spans);
  }

  /**
   * pgWindowRangeText 返回窗口条目的区间文案 `w3 [12.0 MiB,16.0 MiB)`。
   *
   * 服务端 `window`/`part_off`/`part_end` 三者缺一（窗口位点无法判定）⇒ 返回「（区间未知）」，
   * **绝不**用 `w0 [0 B,0 B)` 这类假值充数：运维据此判断「是否重复/错位」时，假值比空值危险。
   *
   * 背景（2026-12-02 生产实测）：同一密文 blob 有多个 4 MiB 窗口条目，只给 `window_part=true`
   * 时它们在列表里**完全一样**，无法判断是重复还是错位。
   */
  function pgWindowRangeText(e) {
    if (!e) { return ''; }
    var hasWindow = e.window !== null && e.window !== undefined && e.window !== '';
    var hasOff = e.part_off !== null && e.part_off !== undefined && e.part_off !== '';
    var hasEnd = e.part_end !== null && e.part_end !== undefined && e.part_end !== '';
    if (!hasWindow || !hasOff || !hasEnd) { return '（区间未知）'; }
    return 'w' + num(e.window) + ' [' + pgBytes(num(e.part_off)) + ',' + pgBytes(num(e.part_end)) + ')';
  }

  /** pgAuthoritativeSpans 归一化服务端权威区间；未提供 ⇒ null（调用方回退到 cells 推断）。 */
  function pgAuthoritativeSpans(gridSpans) {
    if (!Array.isArray(gridSpans) || gridSpans.length === 0) { return null; }
    var out = [];
    gridSpans.forEach(function (sp) {
      var start = num(sp && sp.start);
      var end = num(sp && sp.end);
      if (end > start) { out.push({ start: start, end: end }); }
    });
    return mergeSpanList(out);
  }

  /** mergeSpanList 合并重叠/相邻区间（输入未排序则先排序）。 */
  function mergeSpanList(spans) {
    if (!Array.isArray(spans) || spans.length <= 1) { return spans || []; }
    spans.sort(function (a, b) {
      if (a.start !== b.start) { return a.start - b.start; }
      return a.end - b.end;
    });
    var out = [spans[0]];
    for (var i = 1; i < spans.length; i++) {
      var last = out[out.length - 1];
      var cur = spans[i];
      if (cur.start <= last.end) {
        if (cur.end > last.end) { last.end = cur.end; }
        continue;
      }
      out.push(cur);
    }
    return out;
  }

  /**
   * pgMissingRanges 返回「未缓存区间」列表（按最小长度过滤碎片），最多 limit 段。
   *
   * @param {Array} cells
   * @param {number} minBytes 最小段长（0=不过滤）
   * @param {number} [limit] 最多返回段数（默认 8；超出时 `truncated` 为 true 并给出总段数）
   * @returns {{spans:Array, total:number, truncated:boolean}}
   */
  function pgMissingRanges(cells, minBytes, limit, gridSpans) {
    var minLen = num(minBytes);
    var maxShown = Math.max(1, Math.floor(num(limit) || 8));
    // 与「已缓存区间」（pgCachedSpans，按 refs/前缀填充的**实际字节**）互补：整格口径的
    // 未缓存会与已缓存重叠（生产实测：已缓存 0–5 MiB，未缓存却从 4 MiB 起）。
    var merged = pgSubtractSpans(pgMergeSpans(cells, false), pgCachedSpans(cells, gridSpans))
      .filter(function (s) {
      return (s.end - s.start) >= minLen;
    });
    return {
      spans: merged.slice(0, maxShown),
      total: merged.length,
      truncated: merged.length > maxShown
    };
  }

  /** pgSubtractSpans 从 spans 中减去 holes 覆盖的部分（输入均按 start 升序、段内不重叠）。 */
  function pgSubtractSpans(spans, holes) {
    if (!Array.isArray(holes) || holes.length === 0) { return spans || []; }
    var out = [];
    (Array.isArray(spans) ? spans : []).forEach(function (sp) {
      var cur = { start: num(sp.start), end: num(sp.end) };
      for (var i = 0; i < holes.length; i++) {
        var h = holes[i];
        if (num(h.end) <= cur.start || num(h.start) >= cur.end) { continue; }
        if (num(h.start) > cur.start) {
          out.push({ start: cur.start, end: num(h.start) });
        }
        if (num(h.end) >= cur.end) {
          cur = null;
          break;
        }
        cur = { start: num(h.end), end: cur.end };
      }
      if (cur && cur.end > cur.start) { out.push(cur); }
    });
    return out;
  }

  /** pgSpanText 区间文案：`4.0 MiB–8.0 MiB（4.0 MiB）`。 */
  function pgSpanText(span) {
    var s = span || {};
    return pgBytes(num(s.start)) + '–' + pgBytes(num(s.end)) +
      '（' + pgBytes(num(s.end) - num(s.start)) + '）';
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
    pgRender: pgRender,
    pgFromChunks: pgFromChunks,
    pgChunkState: pgChunkState,
    pgMergeSpans: pgMergeSpans,
    pgCachedSpans: pgCachedSpans,
    pgWindowRangeText: pgWindowRangeText,
    pgClipText: pgClipText,
    pgAuthoritativeSpans: pgAuthoritativeSpans,
    pgSubtractSpans: pgSubtractSpans,
    pgMissingRanges: pgMissingRanges,
    pgSpanText: pgSpanText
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
    module.exports.pgFromChunks = pgFromChunks;
    module.exports.pgChunkState = pgChunkState;
    module.exports.pgMergeSpans = pgMergeSpans;
    module.exports.pgCachedSpans = pgCachedSpans;
    module.exports.pgAuthoritativeSpans = pgAuthoritativeSpans;
    module.exports.pgWindowRangeText = pgWindowRangeText;
    module.exports.pgClipText = pgClipText;
    module.exports.pgSubtractSpans = pgSubtractSpans;
    module.exports.pgMissingRanges = pgMissingRanges;
    module.exports.pgSpanText = pgSpanText;
  }
})();
