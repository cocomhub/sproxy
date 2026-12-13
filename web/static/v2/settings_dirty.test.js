// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// settings_dirty.test.js：设置面板的保存按钮必须「有改动才启用」（编辑面家族同契约）。
//
// 缺陷（2026-12-13 浏览器实测）：`v2-set-tunnel-save` / `v2-set-delete-save` 在未改动时
// 仍 enabled ⇒ 点一下也提交 + toast「已保存」= 虚假反馈，用户也无法判断「我改没改」。

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'settings.js'), 'utf8');

test('隧道开关改动会标脏并同步保存按钮', () => {
  assert.match(src, /var tunnelEdits = /, '需要 tunnelEdits（与 prefsEdits 同源 v2dirty）');
  assert.match(src, /tunnelEdits\.mark\(\); syncTunnelSave\(\)/, 'change 必须标脏 + 同步按钮');
});

test('两个保存按钮都按「值是否偏离基线」启用（共享 helper，不各写一份）', () => {
  assert.match(src, /function syncSaveByDirty\(btn, dirty\)/, '共享 helper');
  assert.match(src, /function syncTunnelSave\(\) \{[\s\S]{0,220}syncSaveByDirty\(/, '隧道走 helper');
  assert.match(src, /function syncPrefsSave\(\) \{ syncSaveByDirty\(/, '删除设置走 helper');
  // 判据必须是「当前值 ≠ 基线」而不是「碰过控件」：改一下再改回去不算改动。
  assert.match(src, /function prefsChanged\(\)/, '值比较');
  assert.match(src, /!!cb\.checked !== tunnelBase/, '隧道比较基线');
  assert.match(src, /prefsBase = currentPrefs\(\)/, '基线在回填/保存后跟进');
  // 未改动时给 title 解释（禁用态必须能自解释，与 syncMetaSave 同文案）
  assert.match(src, /没有需要保存的修改/, '禁用态 title 说明');
});

test('打开 / 关闭 / 保存成功后都要复位基线', () => {
  const open = src.slice(src.indexOf('function open()'), src.indexOf('function open()') + 420);
  assert.match(open, /tunnelEdits\.reset\(\)/, 'open 复位');
  assert.match(open, /syncPrefsSave\(\);\s*\n\s*syncTunnelSave\(\)/, 'open 立即同步按钮');
  const save = src.slice(src.indexOf('function saveTunnel()'), src.indexOf('function saveTunnel()') + 700);
  assert.match(save, /tunnelEdits\.reset\(\)/, '保存成功复位');
  const prefs = src.slice(src.indexOf('function savePrefs()'), src.indexOf('function savePrefs()') + 1600);
  assert.match(prefs, /prefsEdits\.reset\(\);\s*\n\s*prefsBase = currentPrefs\(\);\s*\n\s*syncPrefsSave\(\)/,
    '删除设置保存成功：复位 + 基线跟进 + 同步');
});

test('保存按钮在途用 inflightGuard，且 afterRestore 重新同步（否则保存成功后又变可点）', () => {
  assert.match(src, /inflightGuard\(tSave, saveTunnel, \{ afterRestore: syncTunnelSave \}\)/,
    '隧道保存必须传 afterRestore');
  assert.match(src, /inflightGuard\(dmSave, savePrefs, \{ afterRestore: syncPrefsSave \}\)/,
    '删除设置保存必须传 afterRestore');
  // 回填竞态：保存前发出的 GET 不得在保存成功后覆盖（判据用 dirty-guard 的 prefilled）
  assert.match(src, /allowPrefill\(tunnelEdits\.dirty\(\), tunnelPrefilled\)/, '隧道回填走 allowPrefill');
  assert.match(src, /allowPrefill\(prefsEdits\.dirty\(\), prefsPrefilled\)/, '删除设置回填走 allowPrefill');
});
