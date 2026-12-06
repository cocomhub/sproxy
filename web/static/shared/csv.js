// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// shared/csv.js —— 导出（CSV / TSV）的字段转义**单一事实源**。
//
// 为什么单独一个模块（2026-12-05）：
//   仓里此前有**三份**导出实现，各自漏了不同的东西：
//     · `web/static/issues.js#issuesCSVField`（v1）：只在需要时加引号，**不防公式注入**；
//     · `web/static/v2/console.js#exportIssues`：总是加引号，**不防公式注入**；
//     · `web/static/v2/console.js#exportTasks`：**完全没转义**（文件名含 TAB/换行就把整张表错位）。
//
// 两个必须同时解决的问题：
//   1. **结构**：分隔符/引号/换行必须被引用转义，否则一行数据会串成多行多列。
//   2. **公式注入（CSV Injection / Formula Injection）**：单元格以 `= + - @` 或制表/回车开头时，
//      Excel / LibreOffice / Google Sheets 会**当公式执行**。文件名、路径、URL 都来自用户，
//      导出给管理员/工单系统打开即可触发（OWASP 建议前置单引号转义为文本）。
//
// UMD：浏览器挂 `sharedCsv`，Node 可 require。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.sharedCsv = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  // 公式触发字符：= + - @ 以及制表/回车（部分表格软件把前导空白后的 = 也识别为公式，故一并处理）。
  var RISKY = ['=', '+', '-', '@', '\t', '\r'];

  /** needsFormulaGuard 判断字符串是否会被表格软件当成公式。 */
  function needsFormulaGuard(s) {
    if (!s) { return false; }
    for (var i = 0; i < RISKY.length; i++) {
      if (s.charAt(0) === RISKY[i]) { return true; }
    }
    return false;
  }

  /**
   * cell 把任意值转成**安全的 CSV 单元格**（始终加引号 + 公式注入防护）。
   *
   * 始终加引号是刻意的：导出是给人/别的程序读的，统一形态比"最小加引号"更难出错
   * （规则越少越不容易漏），代价只有文件略大。
   *
   * @param {*} v
   * @returns {string}
   */
  function cell(v) {
    var s = String(v === undefined || v === null ? '' : v);
    if (needsFormulaGuard(s)) { s = "'" + s; }   // 前置单引号 ⇒ 表格软件按文本处理
    return '"' + s.replace(/"/g, '""') + '"';
  }

  /**
   * tsvCell 把任意值转成**安全的 TSV 单元格**。
   *
   * TSV 没有标准引号机制（多数软件不认），因此只能**替换**分隔符与换行，
   * 否则一个含 TAB 的文件名会让整行错列、含换行会让整表错行。
   *
   * @param {*} v
   * @returns {string}
   */
  function tsvCell(v) {
    var s = String(v === undefined || v === null ? '' : v);
    if (needsFormulaGuard(s)) { s = "'" + s; }
    // 制表/换行/回车替换为空格（制表符本身也是公式触发字符，替换后已安全）。
    return s.replace(/[\t\r\n]+/g, ' ');
  }

  /**
   * row 把一组值拼成一行 CSV（含结尾换行不需要）。
   * @param {Array} values
   * @returns {string}
   */
  function row(values) {
    return (values || []).map(cell).join(',');
  }

  return { cell: cell, tsvCell: tsvCell, row: row, needsFormulaGuard: needsFormulaGuard };
});
