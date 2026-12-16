// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// latest-usage-gate.test.js：**列表加载必须用「最新请求胜出」守卫**（node --test 门禁）。
//
// 动机（2026-12-01）：`latest.js` 早已提供 `track(通道)`，但**没人用** ——
// 于是所有列表页都存在「先发的慢响应覆盖后发的新结果」：
//
//	用户点卷 A → 点卷 B → B 先回、A 后回 ⇒ 屏幕显示 A 的内容而切换器写着 B
//	（检查器 Meta 页签更糟：保存后回读被更早的慢响应覆盖回旧值 ⇒ 真的丢数据）
//
// 实测代价：`TestV2Shell_RouteThemeAndEntry` 1/6 概率失败，而我最初在
// `files-inspector.js` 里**又写了一份** gen/nextGen/isCurrent —— 与 `latest.js` 重复实现。
//
// 判据：凡在视图里 `api.json('GET', ...)` 之后 `.then(render)` 的加载函数，
// 必须在 `.then` 里先 `if (<tok>.stale()) return;`，且令牌来自 `v2latest.track`。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const NL = String.fromCharCode(10);

/**
 * 白名单：**不带状态渲染**的 GET（一次性动作 / 探测 / 保存后回读），无需守卫。
 * 每条必须写理由。
 */
const ALLOW = {
  'files-actions.js|loadDeleteMode': '只设置一个下拉框的值（无并发覆盖风险）',
  'files-inspector.js|relPath': '纯路径计算，不是加载器',
  'settings.js|saveCreds': '保存动作里的存在性探测（不是列表渲染）',
  'credentials-flow.js|saveCreds': '保存动作里的凭据校验探测（不是列表渲染）',
  'settings.js|loadPrefs': '单个偏好值，加载一次后不再重复触发',
  'settings.js|loadTunnel': '开关初值（打开面板时读一次）',
  'trash.js|loadRetention': '单个配置值（保留期文案）',
  'mesh-console.js|probeAdmin': '权限探测（只决定按钮可见性）',
  'mesh-console.js|loadMesh': '网格状态（单页唯一数据源，刷新即重渲染）',
  'mesh-console.js|loadHub': 'Hub 节点+统计（同上下文中串行读取）',
  'console.js|loadTrend': 'KPI 单个数字（近 1h 失败数）',
  'console.js|showTaskDetail': '详情弹层（按 id 打开，一次一个）',
  'console.js|archiveCloudIssue': '动作（非加载）',
  'console.js|previewCloudIssue': '动作（非加载）',
  'transfer.js|chainRun': '轮询单组状态的内部读（结果直接喂给本轮编排）',
  'refresh.js|poll': '异步刷新状态的轮询（串行自驱动，结果只用于决定何时 load；load 自身有守卫）',
  'console.js|exportIssues': '导出是一次性动作（不渲染列表，结果直接写文件；没有可被覆盖的视图状态）',
  'console.js|resolveSelectedTasks': '一次性动作（取回被选中任务对象供批量操作），不渲染列表 ⇒ 无过期覆盖问题',
  'upload-chunked.js|uploadChunked': '上传会话状态查询（单会话内串行）',
  'volume-drawer.js|openDetail': '按卷名打开抽屉（一次一个卷）',
  'files-view.js|loadVolumes': '卷下拉选项（初始化一次）',
  'preview.js|ensureUrlSigTTL': '一次性 TTL 配置读取（非列表渲染；结果只写 window.URL_SIG_TTL_MS），无需最新请求胜出',
};

/** 扫描面：全部非测试 JS。 */
function scanTargets() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))
    .filter((n) => n !== 'latest.js')   // 它自己就是实现
    .sort();
}

/** 抽出「函数体」文本（按顶层 `  function name(` 到下一个同级 function 之间）。 */
function functionBodies(src) {
  const lines = src.split(NL);
  const out = [];
  for (let i = 0; i < lines.length; i++) {
    const m = /^  function (\w+)\s*\(/.exec(lines[i]);
    if (!m) { continue; }
    let j = i + 1;
    while (j < lines.length && !/^  function \w+\s*\(/.test(lines[j])) { j += 1; }
    out.push({ name: m[1], body: lines.slice(i, j).join(NL) });
  }
  return out;
}

test('门禁自身有效：能扫到文件与函数', () => {
  const targets = scanTargets();
  assert.ok(targets.length >= 25, `扫描面过窄（${targets.length}），可能读错目录`);
  const bodies = functionBodies(fs.readFileSync(path.join(DIR, 'files-view.js'), encoding_utf8()));
  assert.ok(bodies.length >= 5, 'functionBodies 解析失败（files-view.js 应含多个函数）');
});

function encoding_utf8() { return 'utf8'; }

test('列表加载函数必须有「最新请求胜出」守卫', () => {
  const missing = [];
  for (const f of scanTargets()) {
    const src = fs.readFileSync(path.join(DIR, f), encoding_utf8());
    for (const fn of functionBodies(src)) {
      // 只关心「发 GET 并拿 .then(body)」的加载器
      if (!/api\.json\('GET'/.test(fn.body)) { continue; }
      if (!/\.then\(function/.test(fn.body)) { continue; }
      const key = f + '|' + fn.name;
      if (Object.prototype.hasOwnProperty.call(ALLOW, key)) { continue; }
      const guarded = /latestToken\(|v2latest\.track\(/.test(fn.body) && /\.stale\(\)/.test(fn.body);
      if (!guarded) {
        missing.push(key);
      }
    }
  }
  assert.deepStrictEqual(missing, [],
    '这些列表加载函数缺少「最新请求胜出」守卫（慢响应会覆盖新结果）：' + NL + '  '
    + missing.join(NL + '  ')
    + NL + '修法：在函数里 var tok = latestToken(\'通道\'); 并在 .then 首行 if (tok.stale()) { return; }，'
    + NL + '      或（确实无需守卫）在 ALLOW 里写明理由。');
});

test('不得在视图里自己再造一份代际计数器（必须复用 latest.js）', () => {
  const bad = [];
  for (const f of scanTargets()) {
    const src = fs.readFileSync(path.join(DIR, f), encoding_utf8());
    if (/\bnextGen\s*\(|\bisCurrent\s*\(|var gen = \{/.test(src)) {
      bad.push(f);
    }
  }
  assert.deepStrictEqual(bad, [],
    '这些文件里出现了自造的代际计数器 —— 应统一用 v2/latest.js 的 track()：' + NL + '  ' + bad.join(NL + '  '));
});

test('ALLOW 每一条都必须有理由', () => {
  for (const [k, v] of Object.entries(ALLOW)) {
    assert.ok(v && v.trim().length >= 4, `ALLOW["${k}"] 必须写明理由`);
  }
});
