// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// upload_announce.test.js：上传面板**不能**用 aria-live 播报百分比，只播状态迁移。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：`#v2-uploads` 容器带 `aria-live="polite"`，
// 而每行进度文案每几百毫秒就变一次（`44% · 3.7 MB/s · 剩余 1s`）⇒ 读屏被百分比刷屏，
// 一句完整的话都要等整轮上传结束才听得完。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const src = fs.readFileSync(path.join(__dirname, 'files-actions.js'), 'utf8');
const i18n = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('上传容器不再声明 aria-live', () => {
  const m = html.match(/<div class="uploads" id="v2-uploads"[^>]*>/);
  assert.ok(m, '缺少上传容器');
  assert.ok(!/aria-live/.test(m[0]), '容器不能 aria-live（进度文案会刷屏）');
});

test('状态迁移走 v2dom.announce，且用整句模板 + 命名占位符', () => {
  assert.match(src, /function announceUpload\(msg\)/);
  assert.match(src, /function uploadSay\(tpl, name\)/);
  // 2026-12-13：从 paused 恢复用「继续上传」，首次启动仍是「开始上传」（同一行三元）。
  assert.match(src, /uploadSay\(resumed \? '继续上传 \{\{name\}\}' : '开始上传 \{\{name\}\}', file\.name\)/);
  assert.match(src, /announceUpload\(uploadSay\('已上传 \{\{name\}\}', file\.name\)\);/);
  assert.match(src, /announceUpload\(uploadSay\('上传失败 \{\{name\}\}', file\.name\)\);/);
  // 不允许拼接（英文模式会留中文碎片）。
  assert.ok(!src.includes("'开始上传 ' + file.name"), '不得拼接播报文案');
  for (const k of ['开始上传 {{name}}', '已上传 {{name}}', '上传失败 {{name}}']) {
    assert.ok(i18n.includes(`"${k}"`), `词典缺 ${k}`);
  }
});

test('暂停 / 继续 / 取消也要播报（此前全都没播报）', () => {
  // 缺陷（2026-12-13 实测）：点「暂停」后读屏没有任何反馈 —— 而暂停是**异步生效**的
  // （要等当前分块返回 E_CANCELLED），面板几秒不动，用户以为没按到。
  assert.match(src, /announceUpload\(uploadSay\('正在暂停 \{\{name\}\}', file\.name\)\);/);
  assert.match(src, /announceUpload\(uploadSay\('已暂停 \{\{name\}\}', file\.name\)\);/);
  assert.match(src, /announceUpload\(uploadSay\('已取消上传 \{\{name\}\}', file\.name\)\);/);
  // 恢复上传要用「继续上传」而不是「开始上传」（同一行的语义不同）。
  assert.match(src, /uploadSay\(resumed \? '继续上传 \{\{name\}\}' : '开始上传 \{\{name\}\}'/);
  for (const k of ['正在暂停 {{name}}', '已暂停 {{name}}', '继续上传 {{name}}', '已取消上传 {{name}}']) {
    assert.ok(i18n.includes(`"${k}"`), `词典缺 ${k}`);
  }
});

test('暂停点击后不得乐观显示「已暂停」（真实生效前是「暂停中…」）', () => {
  // 取消要等当前分块返回；计算校验和阶段甚至不可中断 —— 先写「已暂停」会让用户
  // 以为已经停了（实测点暂停后 6 秒仍未真正停）。
  assert.match(src, /item\.pause\.textContent = T\('toast\.pausing'\);/);
  assert.ok(!/item\.pause\.textContent = T\('toast\.paused'\);/.test(src), '不得在点击时直接写「已暂停」');
  assert.ok(i18n.includes("'toast.pausing': '暂停中…'"), '词典缺 pausing');
  assert.ok(i18n.includes("'toast.pausing': 'Pausing…'"), '英文词典缺 pausing');
});
