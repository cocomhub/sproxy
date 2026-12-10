// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// aria_live_gate.test.js：`#v2-live`（读屏播报区）只能由 `v2dom.announce` 写。
//
// 背景（2026-12-10）：`console.js` / `keyboard.js` / `preview.js` / `shell.js` 各写了一份
// 「取 #v2-live 再赋 textContent」——同一语义 5 份实现。任一处想加「播报去抖/清空/语言重播」
// 都要改 5 遍，新视图还会再抄一份。收敛到 `v2dom.announce` 后，本门禁防止回退。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const DIR = __dirname;
const FILES = fs.readdirSync(DIR).filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'));

test('只有 dom.js 允许直接读取 #v2-live 并赋值', () => {
  const bad = [];
  for (const f of FILES) {
    if (f === 'dom.js') { continue; }
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    // 允许「el('v2-live') 之后的兜底分支」（未加载 v2dom 的老页面），但不得是主路径。
    const liveWrites = [...src.matchAll(/getElementById\('v2-live'\)|el\('v2-live'\)/g)].length;
    const announceUses = [...src.matchAll(/announce\(/g)].length;
    if (liveWrites > 0 && announceUses === 0) {
      bad.push(`${f}（直接写 #v2-live 但完全没有 announce 路径）`);
    }
  }
  assert.deepEqual(bad, [], '这些文件直接写播报区而没有走 v2dom.announce');
});

test('dom.js 导出 announce（唯一实现）', () => {
  const dom = fs.readFileSync(path.join(DIR, 'dom.js'), 'utf8');
  assert.match(dom, /function announce\(text\) \{/);
  assert.match(dom, /return \{ announce: announce,/, '必须从 v2dom 导出');
});

test('视图侧只用别名/委托（不得各自实现播报语义）', () => {
  for (const f of ['console.js', 'keyboard.js', 'preview.js', 'shell.js', 'verify-console.js']) {
    const src = fs.readFileSync(path.join(DIR, f), 'utf8');
    assert.ok(src.includes('announce') || src.includes('#v2-live'), `${f} 应有播报路径`);
    if (src.includes("el('v2-live')") || src.includes('getElementById(\'v2-live\')')) {
      assert.match(src, /v2dom/, `${f} 直接碰 #v2-live 时必须先尝试 v2dom.announce`);
    }
  }
});
