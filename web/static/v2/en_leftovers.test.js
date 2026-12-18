// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// en_leftovers.test.js：英文模式下不得残留中文 —— 覆盖「拼接句」与「错误横幅」两类。
//
// 缺陷（2026-12-12 真实浏览器实测：切 en 后逐路由扫可见叶子文本）：
//  1. 任务详情字段栅格 23 处中文（标签/阶段条/三处长句）—— 文案定义在共享的
//     `web/static/cloud-tasks.js`，v2 词典里没有；
//  2. 回收站计数 `1 / 1 项（卷 default）` —— 拼接句，英文模式查不到整句；
//  3. 缓存池面板 `落盘 0 次（峰值 …）` / `#0 · …（不可用）` / `需管理员` / `配置文件声明`；
//  4. 错误横幅中英混排：`凭据清单读取：当前凭据不足或已失效 —— Sign in again …`
//     （`error-text.format` 只按段翻译，整句词条永不命中）。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
const ct = fs.readFileSync(path.join(__dirname, '..', 'shared', 'cloud-tasks-format.js'), 'utf8');
const trash = fs.readFileSync(path.join(__dirname, 'trash.js'), 'utf8');
const cache = fs.readFileSync(path.join(__dirname, '..', 'shared', 'cache-pools-format.js'), 'utf8');
const errText = fs.readFileSync(path.join(__dirname, 'error-text.js'), 'utf8');

test('任务详情的字段标签与阶段条都进词典', () => {
  for (const s of ['任务 ID', '文件名', '产物', '体积', '已下载', '最后阶段', '当前阶段', '尝试次数',
    '失败类别', '失败原文', '部分产物', '源 URL', '转存目标', '落点', '校验和', '创建时间', '更新时间',
    '未知（查看错误详情）']) {
    assert.ok(dict.includes('"' + s + '":'), `词典缺任务详情词条：${s}`);
  }
  assert.ok(dict.includes('"保留（按保留期自动清理）":'), '缺「产物保留」整句');
  assert.ok(dict.includes('"暂无分块状态（下载开始后按 1MiB 小块显示）":'), '缺分块状态整句');
});

test('阶段条名称在渲染期按语言取（不靠「符号×阶段」组合词条）', () => {
  // 为什么不用 `data-i18n`：那样会与既有通用词条冲突（`"校验": "Checksum"`），
  // 而逐组合加词条要 4 符号 × 4 阶段。
  assert.match(ct, /function ctStageName\(key\) \{/);
  assert.match(ct, /const EN = \{ resolving: 'Resolve', downloading: 'Download', verifying: 'Verify', transferring: 'Transfer' \};/);
  assert.match(ct, /ctEsc\(ctStageName\(st\[0\]\)\)/);
  // 语言切换后详情必须重渲染（否则阶段条留着切换前那种语言）
  const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
  assert.match(consoleSrc, /if \(dt && !dt\.hidden && lastDetailResp\) \{/);
  assert.match(consoleSrc, /if \(I && I\.apply\) \{ I\.apply\(\); \}/, '重渲染后必须重跑 i18n 管线');
});

test('终态任务的阶段字段叫「最后阶段」（不得出现「状态=失败 + 当前阶段=下载中」）', () => {
  assert.match(ct, /function ctStageFieldLabel\(status\) \{/);
  assert.match(ct, /\{ label: ctStageFieldLabel\(t\.status\), value: ctEsc\(ctStageLabel\(d\.stage\)\) \}/,
    '字段栅格必须用 ctStageFieldLabel 而不是写死「当前阶段」');
});

test('回收站计数走整句模板（拼接句在英文模式永不命中）', () => {
  assert.match(trash, /tpText\('\{\{n\}\} \/ \{\{total\}\} 项（卷 \{\{vol\}\}）'/);
  assert.ok(dict.includes('"{{n}} / {{total}} 项（卷 {{vol}}）":'), '缺回收站计数整句词条');
  assert.ok(!/\+ ' 项（卷 ' \+/.test(trash), '不得再拼接计数文案');
});

test('缓存池面板的拼接句走模板', () => {
  assert.match(cache, /function cacheTp\(/);
  assert.match(cache, /cacheTp\('落盘 \{\{n\}\} 次（峰值 \{\{peak\}\}，快照 \{\{snap\}\} 次 \/ 峰值 \{\{snapPeak\}\}）'/);
  assert.match(cache, /cacheTp\('\{\{base\}\}（不可用）'/);
  for (const k of ['需管理员', '配置文件声明', '淘汰 {{rounds}} 轮 / {{entries}} 条（峰值 {{peak}}）',
    '落盘 {{n}} 次（峰值 {{peak}}，快照 {{snap}} 次 / 峰值 {{snapPeak}}）', '{{base}}（不可用）']) {
    assert.ok(dict.includes('"' + k + '":'), `词典缺缓存池词条：${k}`);
  }
});

test('error-text 整句优先翻译（避免「中文 + 英文 hint」混排）', () => {
  assert.match(errText, /var whole = tr\(info\.text \+ ' —— ' \+ info\.hint\);/,
    '必须先尝试整句');
  assert.match(errText, /if \(whole && whole !== info\.text \+ ' —— ' \+ info\.hint\) \{ return whole; \}/,
    '整句命中就用整句');
  assert.ok(dict.includes('"凭据清单读取：当前凭据不足或已失效":'), '缺该整句词条');
});
