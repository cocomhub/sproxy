// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// config_diff_summary.test.js：配置保存必须说清「提交了哪些字段」，且不得提交幽灵字段。
//
// 缺陷（2026-12-11 实测）：
//  1. 保存成功只弹一句「配置已更新」—— 用户看不到提交了哪几个字段，改错也无从察觉。
//  2. 更糟的是**幽灵字段**：`fill()` 以前把服务端原始 JSON 当基线（未配置的键不存在/为空），
//     而表单显示默认值（info/text/0）⇒ diff 把「没配置」误判成改动。实测：只改日志级别，
//     PUT 里却带上了 `log_format: "text"`（服务端返回的是空串）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'config-console.js'), 'utf8');
const mod = require('./config-console.js');

test('formatDiffSummary：字段名（共 N 个字段），空 diff 返回空串', () => {
  assert.equal(mod.formatDiffSummary({}), '');
  assert.equal(mod.formatDiffSummary(null), '');
  assert.equal(mod.formatDiffSummary({ log_level: 'debug' }), '日志级别（共 1 个字段）');
  assert.equal(mod.formatDiffSummary({ log_level: 'debug', max_upload_bytes: 1 }),
    '日志级别、上传上限（共 2 个字段）');
});

test('FIELD_LABELS 覆盖全部可编辑字段（避免摘要里出现英文 key）', () => {
  const editable = /var EDITABLE = \[([\s\S]*?)\];/.exec(src);
  assert.ok(editable, '找不到 EDITABLE');
  const keys = [...editable[1].matchAll(/'([a-z_]+)'/g)].map((m) => m[1]);
  assert.ok(keys.length >= 8, `EDITABLE 解析异常：${keys.length}`);
  for (const k of keys) {
    assert.ok(mod.FIELD_LABELS[k], `字段 ${k} 缺中文名（摘要会掉出英文 key）`);
  }
});

test('基线取「表单规范化值」而不是服务端原始 JSON（防幽灵字段）', () => {
  const fillSeg = src.slice(src.indexOf('function fill(cfg)'), src.indexOf('function collect()'));
  assert.ok(fillSeg.length > 0);
  assert.match(fillSeg, /var baseline = collect\(\);/, 'fill 必须用 collect() 的结果做基线');
  assert.match(fillSeg, /original = baseline\.ok \? baseline\.fields : \(cfg \|\| \{\}\);/);
  assert.ok(!/^\s*original = cfg;$/m.test(fillSeg), '不得再直接把原始 cfg 当基线');
});

test('保存成功后横幅列出已提交字段（且在 load 之后写，避免被 banner 清空）', () => {
  const saveSeg = src.slice(src.indexOf('function save()'), src.indexOf('  var inited = false;'));
  assert.match(saveSeg, /var summary = formatDiffSummary\(diff\);/);
  // 文案必须走**整句模板**（`tp('配置已更新（{{n}} 个字段）', …)`），不得字符串拼接（i18n-coverage 会报碎片）。
  assert.match(saveSeg, /tp\('配置已更新（\{\{n\}\} 个字段）', \{ n: Object\.keys\(diff\)\.length \}\)/);
  assert.match(saveSeg, /return load\(true\)\.then\(function \(\) \{/, '摘要必须在 load 之后写');
  assert.match(saveSeg, /banner\(tp\('已提交：\{\{summary\}\}', \{ summary: summary \}\)\)/);
});
