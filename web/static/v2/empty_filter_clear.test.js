// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// empty_filter_clear.test.js：「清除搜索或筛选条件可查看全部」这句话必须配一个按钮。
//
// 缺陷（2026-12-13 浏览器实测）：传输页 / 事项页 / 回收站三处空态都只有这句副说明，
// 没有任何按钮 —— 用户得自己挨个去清搜索框和下拉。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const dom = fs.readFileSync(path.join(__dirname, 'dom.js'), 'utf8');
const consoleSrc = fs.readFileSync(path.join(__dirname, 'console.js'), 'utf8');
const trash = fs.readFileSync(path.join(__dirname, 'trash.js'), 'utf8');

test('emptyFilterHint 支持 onClear，applyEmptyHint 渲染按钮', () => {
  assert.match(dom, /typeof st\.onClear === 'function'/, 'onClear 是可选入参');
  assert.match(dom, /label: '清除筛选'/, '按钮文案走同一条目（由 tp 翻译）');
  assert.match(dom, /data-empty-clear/, '按钮可识别（也用于清理上一次的残留）');
  assert.match(dom, /old\.parentNode\.removeChild\(old\)/, '无 action 时必须移除旧按钮');
});

test('三处空态都给了 onClear', () => {
  assert.match(consoleSrc, /emptyFilterHint\('任务', \{[\s\S]{0,160}onClear: clearTaskFilters/, '传输页');
  assert.match(consoleSrc, /emptyFilterHint\('待处理事项', \{[^}]*onClear: clearIssueFilters/, '事项页');
  assert.match(trash, /emptyFilterHint\('条目', \{[\s\S]{0,200}onClear: function/, '回收站');
});

test('清除筛选必须同时清「状态 + 控件 + URL」', () => {
  const seg = consoleSrc.slice(consoleSrc.indexOf('function clearTaskFilters'), consoleSrc.indexOf('function clearTaskFilters') + 700);
  assert.match(seg, /tasks\.q = ''/, '清状态');
  assert.match(seg, /v2-cs-tasks-q/, '清控件显示值');
  assert.match(seg, /v2-cs-tasks-status/, '清筛选下拉');
  assert.match(seg, /syncTaskHash\(\)/, 'URL 也要清（筛选进 URL ⇒ 不清就与界面不一致）');
});
