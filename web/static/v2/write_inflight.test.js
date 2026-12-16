// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// write_inflight.test.js：写按钮必须接在途保护（防连点），且被保护的函数要**返回 Promise**。
//
// 缺陷（2026-12-07，人工使用体验）：设置面板四个写按钮 + 卷抽屉两个「保存」此前都没有在途保护 ——
// 慢网络下"没反馈 ⇒ 连点"会把同一个 PUT 发好几次（注册按钮连点 = 注册两次，服务端每次签发新凭据）。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const settings = fs.readFileSync(path.join(__dirname, 'settings.js'), 'utf8');
const credflow = fs.readFileSync(path.join(__dirname, 'credentials-flow.js'), 'utf8');
const drawer = fs.readFileSync(path.join(__dirname, 'volume-drawer.js'), 'utf8');

test('settings：四个写按钮（保存凭据/隧道开关/注册/删除方式）都接 inflightGuard', () => {
  // 变量名 ←元素 id 的映射（接线写法是 `var x = el('<id>')` 后单独一行 addEventListener）。
  const byIdVar = { 'v2-set-save': 'save', 'v2-set-tunnel-save': 'tSave', 'v2-reg-submit': 'rs', 'v2-set-delete-save': 'dmSave' };
  for (const [id, v] of Object.entries(byIdVar)) {
    const decl = settings.indexOf(`var ${v} = el('${id}')`);
    assert.ok(decl >= 0, `${id} 的元素声明应存在（变量 ${v}）`);
    const near = settings.slice(decl, decl + 400);
    assert.ok(near.includes(`inflightGuard(${v}`), `${id} 必须用 inflightGuard 包装（否则连点重复提交）`);
  }
});

test('settings：被保护的写函数必须 return Promise（否则 guard 不会禁用按钮）', () => {
  assert.match(settings, /return flow\.saveCreds\(/, 'saveCreds 要 return');
  assert.match(credflow, /return api\.json\('GET', '\/api\/files\?limit=1'\)/, 'credentials-flow.saveCreds 要 return');
  assert.match(settings, /return api\.json\('PUT', '\/api\/config', \{/, 'saveTunnel 要 return');
  assert.match(settings, /return window\.registerTOTPByCore\(\{\}, owner\)/, 'register 要 return');
  assert.match(settings, /if \(mode !== 'hard'\) \{ return commit\(\); \}/, 'savePrefs 软删分支也要 return');
});

test('卷抽屉：两个「保存」按钮都接 inflightGuard 且透传 Promise', () => {
  assert.match(drawer, /inflightGuard\(save, function \(\) \{ return saveBlockPolicy\(sec\); \}\)/);
  assert.match(drawer, /inflightGuard\(save, function \(\) \{ return saveCache\(cb\); \}\)/);
});
