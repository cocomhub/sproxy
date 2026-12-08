// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// tunnel_scope.test.js：「加密隧道」开关必须在界面上写明只影响旧版页面。
//
// 缺陷（2026-12-07，人工使用体验）：`web_tunnel` 只被旧版页面（web/static/app.js）读取以决定数据面默认
// 是否走隧道；v2 页面始终直连 + SproxySig。v2 却在「连接设置」与「配置」两处都摆着这个复选框，保存后还提示
// 「隧道开关已保存」—— 用户以为 v2 会改走隧道，实际没有任何变化。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
const dict = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');

test('两处隧道开关都带有作用域说明', () => {
  const hits = html.split('只影响旧版页面').length - 1;
  assert.ok(hits >= 2, `「只影响旧版页面」至少出现 2 次（连接设置 + 配置），实际 ${hits}`);
  // 说明必须紧邻两个复选框所在的分区。
  assert.match(html, /v2-set-tunnel[\s\S]{0,300}只影响旧版页面/);
  assert.match(html, /v2-cfg-web-tunnel[\s\S]{0,300}只影响旧版页面/);
});

test('说明文案在词典里（i18n 覆盖）', () => {
  assert.match(dict, /"只影响旧版页面（\/ui\/）；v2 页面始终直连 \+ SproxySig 签名。":/);
});
