// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// i18n-lookup.test.js —— `lookup()` 的分支判据（**纯函数**，不需要浏览器）。
//
// 背景（2026-12-03 实测）：英文模式下上传完成的 toast 显示 `已上传 s-a.txt` ——
// 因为 `lookup()` 的「拼接型」拆分原先**以「文案含数字」为前提**（怕误伤长句），
// 而 `'已上传 ' + 文件名` 没有数字 ⇒ 永远查不到 ⇒ 静默残留中文。
//
// 修法：新增「固定前缀 + **非中文尾部**」分支。三条边界必须锁死：
//   ① 纯中文前缀 + ASCII 尾部 ⇒ 翻译（`已上传 a.txt`）；
//   ② 尾部仍含中文 ⇒ **不翻译**（那是整句，局部替换会产出中英混杂）；
//   ③ 整句里出现词典词条前缀 ⇒ 不误伤（尾含中文即被 ② 拦住）。

'use strict';

const test = require('node:test');
const assert = require('node:assert');
const i18n = require('./i18n.js');

const CJK = /[\u4e00-\u9fa5]/;

test('固定前缀 + ASCII 尾部：必须翻译且保留尾部', () => {
  const got = i18n.text('已上传 s-a.txt');
  assert.strictEqual(got, 'Uploaded s-a.txt', `got ${JSON.stringify(got)}`);
});

test('尾部含中文：不得局部替换（否则中英混杂）', () => {
  const cases = ['已上传 中文文件名.txt', '文件已上传到服务器', '已上传至远端'];
  for (const src of cases) {
    const got = i18n.text(src);
    assert.ok(
      got === '' || !/[A-Za-z]/.test(got),
      `"${src}" 被局部翻译成 ${JSON.stringify(got)} —— 尾部含中文时必须放弃`,
    );
  }
});

test('词典里的整句仍然精确命中（不被前缀分支抢先）', () => {
  const keys = Object.keys(i18n.ZH2EN).filter((k) => i18n.ZH2EN[k]);
  assert.ok(keys.length > 400, '词典过小，用例无意义');
  let checked = 0;
  for (const k of keys) {
    if (CJK.test(k) === false) continue;
    const got = i18n.text(k);
    assert.strictEqual(got, i18n.ZH2EN[k], `词条 "${k}" 未精确命中（got ${JSON.stringify(got)}）`);
    if (++checked >= 200) break;
  }
  assert.ok(checked >= 50, `只校验到 ${checked} 条，扫描面过窄`);
});

test('数字模板仍优先于前缀分支（回归：`共 5 项` 不能走前缀路径）', () => {
  const got = i18n.text('共 5 项');
  assert.ok(got.includes('5'), `got ${JSON.stringify(got)}`);
  assert.ok(!CJK.test(got), `数字模板未命中，仍含中文：${JSON.stringify(got)}`);
});

// ── 命名占位符（2026-12-06）──
//
// 背景：带变量的文案此前只能整句固定（`没有匹配的结果`），因为拼接片段无法翻译。
// 现在整句进词典、变量用 `{{name}}` 在**翻译之后**回填。
test('tp 支持命名占位符：中文回填、英文用词典模板回填', () => {
  const i18n = require('./i18n.js');
  const zh = i18n.tp('没有匹配「{{q}}」的{{label}}', { q: 'abc', label: '任务' });
  assert.strictEqual(zh, '没有匹配「abc」的任务', '中文模式必须回填占位符（不能残留字面量）');
  // 英文模式：词典模板 + 回填（词条里 q 在引号内、label 在 No 后面 —— 中英语序不同也各自正确）。
  // 注意：不能用 `setLang`（它要操作 DOM）；直接断言词典模板 + fill 的组合语义。
  const tpl = i18n.ZH2EN['没有匹配「{{q}}」的{{label}}'];
  assert.ok(tpl, '词典里必须有带占位符的整句');
  const en = i18n.fill(tpl, { q: 'abc', label: 'tasks' });
  assert.ok(en.indexOf('{{') === -1, '不得残留占位符: ' + en);
  assert.ok(en.indexOf('tasks') !== -1 && en.indexOf('abc') !== -1, '译文必须含变量值: ' + en);
});

test('tp 无 params 时占位符原样保留（避免误删模板）', () => {
  const i18n = require('./i18n.js');
  const out = i18n.tp('没有匹配「{{q}}」的{{label}}');
  assert.ok(out.indexOf('{{q}}') !== -1, '未提供参数时不应吞掉模板');
});
