// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// config_dirty.test.js：配置分区的「未保存改动」标记（2026-12-11 实测缺口）。
//
// 缺陷背景：dirty 跟踪此前只用于**阻断异步回填**（`allowPrefill`）—— 用户改完字段界面毫无变化，
// 只有某次刷新被阻断时才冒出一条横幅；用户无法判断「我改了到底存没存」。
// 与设置面板、卷规则编辑同一语义：编辑即标记、保存/重新载入即清除。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const read = (f) => fs.readFileSync(path.join(__dirname, f), 'utf8');
const src = read('config-console.js');
const html = read('index.html');

test('「未保存的改动」标记存在且默认隐藏', () => {
  assert.match(html, /id="v2-cfg-dirty"[^>]*hidden[^>]*>未保存的改动</);
  // class 在 id 之前（属性顺序按源码）。
  assert.match(html, /class="pill pill-warn" id="v2-cfg-dirty"/);
});

test('记脏/清脏只有两个出口（禁止只调 cfgEdits.mark 而漏掉标记）', () => {
  assert.match(src, /function markDirty\(\) \{\s*\n\s*cfgEdits\.mark\(\);\s*\n\s*syncDirtyBadge\(true\);/);
  assert.match(src, /function clearDirty\(\) \{\s*\n\s*cfgEdits\.reset\(\);\s*\n\s*syncDirtyBadge\(false\);/);
  // 全仓只允许各出现**一次**（就在这两个 helper 里）；多一处就是绕过标记的裸改。
  assert.strictEqual((src.match(/cfgEdits\.mark\(\);/g) || []).length, 1, 'cfgEdits.mark 只允许在 markDirty 内');
  assert.strictEqual((src.match(/cfgEdits\.reset\(\);/g) || []).length, 1, 'cfgEdits.reset 只允许在 clearDirty 内');
  // 输入与变更事件都必须走 markDirty。
  assert.match(src, /addEventListener\('input', function \(\) \{ markDirty\(\); \}\)/);
  assert.match(src, /addEventListener\('change', function \(\) \{ markDirty\(\); \}\)/);
  // 保存成功与「重新载入」都必须清掉标记。
  assert.ok((src.match(/clearDirty\(\)/g) || []).length >= 3, '保存成功 / 重新载入 / 成功回填三处都要清');
});

test('标记可被门禁/e2e 断言（data-dirty，不依赖文案或颜色）', () => {
  assert.match(src, /pane\.setAttribute\('data-dirty', on \? '1' : '0'\);/);
});
