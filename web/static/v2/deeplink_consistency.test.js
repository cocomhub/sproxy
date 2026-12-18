// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// deeplink_consistency.test.js：深链（URL）与界面必须一致，且筛选状态要可分享。
//
// 缺陷（2026-12-12 真实浏览器实测）：
//  1. `#/console/cache` / `#/console/verify` / `#/console/config`（属于 **system 域**的分区）
//     被静默回落到控制台默认分区 —— 界面渲染的是「概览」，URL 却停在错地址；
//     刷新/收藏/分享拿到的都与所见不符。
//  2. 审计筛选（action/actor/volume/since/limit）只存在内存里：刷新、复制链接、后退都丢，
//     而文件搜索（#2276）与传输筛选早已进 URL —— 同一族功能两种行为。
//  3. 审计「导出 JSON」失败时写入的提示与「进页面加载失败」一字不差（`errText` 对 403 归一），
//     用户点了导出看不出发生了什么。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
// 深链/hash 解析纯函数已抽到 shared/console-format.js（2026-12-18）：相关断言改读该文件。
const fmtSrc = fs.readFileSync(path.join(__dirname, '..', 'shared', 'console-format.js'), 'utf8');
const auditSrc = fs.readFileSync(path.join(__dirname, 'audit-console.js'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

function fnBody(src, name) {
  const i = src.indexOf('function ' + name + '(');
  assert.ok(i > 0, `找不到 ${name}`);
  const rest = src.slice(i);
  const end = rest.search(/\n  (?:function |var |\/\*\*)/);
  return end > 0 ? rest.slice(0, end) : rest;
}

test('跨域分区必须纠正 URL，不得静默回落本域默认值', () => {
  const body = fnBody(fmtSrc, 'parseConsoleHash');
  assert.match(body, /var owner = domainOf\(section\);/, '必须判断分区属于哪个域');
  assert.match(body, /redirect: owner \+ '\/' \+ section/, '跨域时给出纠正目标');
  // 纠正发生在调用点（parseConsoleHash 只返回 params）⇒ 两处都必须拼回 query。
  const uses = consoleSrc.match(/h\.redirect \+ queryOf\(h\.params\)/g) || [];
  assert.ok(uses.length >= 2, `纠正时必须保留查询参数（实际 ${uses.length} 处）`);
  assert.match(fmtSrc, /function queryOf\(/, 'queryOf 必须存在');
  // 两处入口（hashchange + init 首帧）都要走纠正
  const hits = consoleSrc.match(/h\.redirect/g) || [];
  assert.ok(hits.length >= 2, `纠正必须覆盖 hashchange 与首帧（实际 ${hits.length} 处）`);
});

test('审计筛选进 URL（与文件搜索/传输筛选同口径）', () => {
  assert.match(auditSrc, /function syncHash\(\)/, '必须有 syncHash');
  assert.match(auditSrc, /function applyParams\(params\)/, '必须能从 URL 回填');
  const initBody = fnBody(auditSrc, 'init');
  assert.match(initBody, /if \(params\) \{ applyParams\(params\); \}/, 'init 必须接收并回填参数');
  assert.match(initBody, /syncHash\(\);/, '「查询」必须同步 URL');
  // 重置也要清掉 URL 参数（否则刷新又把旧筛选项带回来）
  const resetSeg = auditSrc.slice(auditSrc.indexOf('v2-au-reset'));
  assert.match(resetSeg.slice(0, 600), /syncHash\(\);/, '「重置」必须同步 URL');
  assert.match(consoleSrc, /window\.v2audit\.init\(params\)/, 'setPane 必须把 URL 参数传给 audit');
});

test('导出失败必须能归因到这次点击', () => {
  const i = auditSrc.indexOf('function exportNdjson(');
  const body = auditSrc.slice(i, auditSrc.indexOf('\n  }\n', i));
  assert.match(body, /导出失败：\{\{msg\}\}/, '失败文案必须带动作前缀（否则与加载失败一字不差）');
  assert.match(dict, /"导出失败：\{\{msg\}\}"/, '词典缺该整句词条');
});

test('分页禁用箭头必须自解释（title 说明原因）', () => {
  // 两处（任务 / 事项）同一口径：禁用时给 title，恢复可用时清掉。
  const m = consoleSrc.match(/prev\.setAttribute\('title', tip[I]?\('已在第一页'\)\)/g) || [];
  const n = consoleSrc.match(/next\.setAttribute\('title', tip[I]?\('已是最后一页'\)\)/g) || [];
  assert.ok(m.length >= 2, `两处分页器都要设置「已在第一页」（实际 ${m.length}）`);
  assert.ok(n.length >= 2, `两处分页器都要设置「已是最后一页」（实际 ${n.length}）`);
  assert.match(consoleSrc, /prev\.removeAttribute\('title'\)/, '可用时必须清掉（title 是禁用原因，不是永久标签）');
  assert.match(dict, /"已在第一页"/);
  assert.match(dict, /"已是最后一页"/);
});
