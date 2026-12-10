// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// issues_pane_ux.test.js：待处理事项分区的「可排障」契约（导出列 / 扫描忙碌 / 窄屏路径跨行）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：
//   · CSV 只有 id/kind/volume/path/status/attempts/last_seen/detail ⇒ 排障要的
//     「存在多久 / 会不会自动重试 / 底层错误 / 处置说明」全得回页面逐条 hover；
//   · 「立即扫描」只把按钮变灰（大库要跑几十秒）⇒ 用户以为没反应继续点；结果只有 toast（读屏读不到）；
//   · 窄屏卡片化时「路径/说明」列只有 126px 宽，长路径折成 6 行。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const css = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');

test('导出 CSV 覆盖排障字段（存在时长/下次重试/可重试/底层错误/处置说明）', () => {
  const i = consoleSrc.indexOf('function writeIssuesCSV');
  assert.ok(i > 0, '缺少 writeIssuesCSV');
  const seg = consoleSrc.slice(i, i + 900);
  for (const col of ['first_seen', 'next_retry_at', 'retryable', 'last_error', 'resolution', 'occurrences']) {
    assert.ok(seg.includes(`'${col}'`), `CSV 缺列 ${col}`);
  }
});

test('「立即扫描」忙碌时改文案 + aria-busy，并播报结果', () => {
  const i = consoleSrc.indexOf("var iscan = el('v2-cs-issues-scan');");
  assert.ok(i > 0, '缺少扫描按钮接线');
  const seg = consoleSrc.slice(i, i + 1600);
  assert.match(seg, /iscan\.textContent = '扫描中…';/, '必须显示「扫描中…」');
  assert.match(seg, /iscan\.setAttribute\('aria-busy', 'true'\);/, '必须标记 aria-busy');
  assert.match(seg, /iscan\.removeAttribute\('aria-busy'\)/, '结束后要复位');
  assert.match(seg, /announce\(msg\)/, '结果要播报（不能只靠 toast）');
});

test('窄屏事项表的「路径/说明」跨整行并允许任意断行', () => {
  // 断行统一由既有 `.table td.clip` 承担（2026-12-11：`td.ipath` 只负责跨整行，
  // 断行规则若写在媒体查询里，桌面端 204 字符 URL 会把表格撑到 2038px）。
  assert.match(consoleSrc, /path\.className = 'ipath clip';/);
  assert.match(consoleSrc, /if \(it\.path\) \{ path\.title = it\.path;/, '长路径要有 title');
  assert.match(css, /\.table\.cards-narrow td\.ipath \{ grid-column: 1 \/ -1; \}/);
  assert.match(css, /\.table td\.clip \{ overflow-wrap: anywhere; word-break: break-word; \}/);
});
