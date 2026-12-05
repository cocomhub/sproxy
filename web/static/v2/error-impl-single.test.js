// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// error-impl-single.test.js：错误文案映射必须**只有一个实现**（node --test）。
//
// 动机（2026-11-30 二次踩到）：把映射接入 15 个视图时，我在**每个文件**里注入了同名的
// 4 行局部 helper（`errText` / `errTech`）⇒ **16 份重复实现**。后果：
//   - 改判据（如「已中文化的消息直接展示」）要改 16 处，漏一处就是行为不一致；
//   - 局部 helper 与 IIFE 形参作用域耦合，直接导致 docs/feature-review/15 的 ReferenceError。
//
// 判据：
//   1. 只允许 `error-text.js` 提供实现（`function errText/errTech/errInfo/describeError`
//      不得出现在其它文件）；
//   2. 视图侧一律是**别名**（`var errText = ... window.v2err.text ...`）且必须带
//      `typeof window !== 'undefined'` 守卫（否则 node 侧 require 该文件时 ReferenceError）；
//   3. `index.html` 中 `error-text.js` 必须是最早加载的 v2 脚本之一（别名在求值期取）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const DIR = __dirname;
const IMPL_RE = /function\s+(errText|errTech|errInfo|describeError)\s*\(/;
const ALIAS_RE = /var\s+(errText|errTech|errInfo|describeError)\s*=/;

function sources() {
  return fs.readdirSync(DIR)
    .filter((n) => n.endsWith('.js') && !n.endsWith('.test.js'))
    .map((n) => path.join(DIR, n));
}

test('门禁自身有效：能扫到 v2 源文件', () => {
  const n = sources().length;
  assert.ok(n >= 20, `应扫到 ≥20 个 v2 源文件，实际 ${n}`);
});

test('错误映射实现只能出现在 error-text.js', () => {
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js') { continue; }
    const src = fs.readFileSync(f, 'utf8');
    if (IMPL_RE.test(src)) { bad.push(`${name}: 出现了 ${IMPL_RE.exec(src)[0]}`); }
  }
  assert.deepStrictEqual(bad, [],
    '错误映射必须单一实现（error-text.js），其它文件只能用别名：\n  ' + bad.join('\n  '));
});

test('视图侧的别名必须带 typeof window 守卫（否则 node 侧 require 会炸）', () => {
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js') { continue; }
    const lines = fs.readFileSync(f, 'utf8').split('\n');
    for (let i = 0; i < lines.length; i++) {
      if (!ALIAS_RE.test(lines[i])) { continue; }
      const line = lines[i];
      if (!line.includes("typeof window !== 'undefined'")) {
        bad.push(`${name}:${i + 1} ${line.trim().slice(0, 90)}`);
      }
    }
  }
  assert.deepStrictEqual(bad, [],
    '别名必须写成 `(typeof window !== \'undefined\' && window.v2err) ? …`：\n  ' + bad.join('\n  '));
});

test('index.html 中 error-text.js / banner.js 必须先于其它 v2 视图脚本', () => {
  const html = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');
  const tags = [...html.matchAll(/<script src="([^"]+)"><\/script>/g)].map((m) => m[1]);
  const deps = ['util.js', 'dom.js', 'count.js', 'error-text.js', 'banner.js', 'inflight.js', 'latest.js', 'copy.js', 'dirty-guard.js'];
  // 首个**业务视图**脚本（排除自身依赖与外部 shared/sclient/vendor）。
  const firstV2 = tags.findIndex((t) => t.endsWith('.js') && !t.startsWith('../') && !deps.includes(t));
  assert.ok(firstV2 > 0, 'index.html 应加载 v2 视图脚本');
  for (const dep of deps) {
    const idx = tags.indexOf(dep);
    assert.ok(idx >= 0, `index.html 必须加载 ${dep}`);
    assert.ok(idx <= firstV2,
      `${dep}（#${idx}）必须先于首个 v2 视图脚本（#${firstV2} = ${tags[firstV2]}）`);
  }
});

test('视图不得直连 window.v2errorText（必须走 window.v2err 别名）', () => {
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js') { continue; }
    const src = fs.readFileSync(f, 'utf8');
    if (src.includes('window.v2errorText')) { bad.push(name); }
  }
  assert.deepStrictEqual(bad, [],
    '视图应使用别名（window.v2err.text/tech/info），不得直连 window.v2errorText：\n  '
    + bad.join('\n  '));
});

test('用到 errText/errTech/errInfo/describeError 的文件必须有对应别名定义', () => {
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js') { continue; }
    const lines = fs.readFileSync(f, 'utf8').split('\n');
    const defined = new Set();
    const used = new Set();
    for (const line of lines) {
      const d = ALIAS_RE.exec(line);
      if (d) { defined.add(d[1]); }
      for (const u of line.matchAll(/\b(errText|errTech|errInfo|describeError)\s*\(/g)) { used.add(u[1]); }
    }
    for (const u of used) {
      if (!defined.has(u)) { bad.push(`${name}: 使用 ${u}() 但未定义别名`); }
    }
  }
  assert.deepStrictEqual(bad, [],
    '缺少别名定义会直接 ReferenceError（错误提示完全消失，见 docs/feature-review/15）：\n  '
    + bad.join('\n  '));
});

test('视图的 banner() 必须委托 v2banner.show（不得各写一份渲染实现）', () => {
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js' || name === 'banner.js') { continue; }
    const lines = fs.readFileSync(f, 'utf8').split('\n');
    for (let i = 0; i < lines.length; i++) {
      if (!/function (banner|cacheBanner|secBanner)\s*\(/.test(lines[i])) { continue; }
      // 取该函数块（到下一个同级 '  }' 为止，最多 12 行）
      const block = lines.slice(i, i + 12).join('\n');
      if (!block.includes('v2banner.show')) {
        bad.push(`${name}:${i + 1} ${lines[i].trim()}`);
      }
    }
  }
  assert.deepStrictEqual(bad, [],
    '状态横幅渲染必须委托 v2/banner.js（12 份逐份演化的实现已两次导致漂移）：\n  '
    + bad.join('\n  '));
});

test('v2 目录里手写 banner 类名必须位于「已委托 v2banner」的函数内', () => {
  // 背景（2026-12-05）：上面那条门禁只认**函数名** `banner|cacheBanner|secBanner`，于是
  // `setState` / `setGroupState` / `setSyncState` 这些名字的自实现全部逃过检查 ——
  // transfer.js 的 3 处状态横幅、volume-drawer 的表单错误块都没委托，因此拿不到 aria-live
  // 播报，也没有「重试」入口。改按**行为**判定：出现手写 banner 类名的函数体必须含委托。
  //
  // 允许的例外只有两处（唯一实现的降级分支/工厂）：banner.js（实现本体）、dom.js（bannerOf 工厂）。
  const allow = new Set(['banner.js', 'dom.js']);
  // 已核实「不需要走 v2banner」的实现（必须写明理由，避免变成无声放行）：
  //  - files-view.js:setState —— 自带 `#v2-files-retry` 重试按钮（e2e 契约），已补 aria-live；
  //  - settings.js:register —— 首次注册的**静态信息块**（不是状态变化，无需播报）；
  //  - volume-drawer.js:renderBlockPolicy —— 只读说明块（静态文案）；
  //  - volume-drawer.js:? —— 保存表单的错误块，用 `role="alert"`（比 aria-live 更直接）。
  const exempt = new Set([
    'files-view.js:setState',
    'settings.js:register',
    'volume-drawer.js:renderBlockPolicy',
    'volume-drawer.js:errs',
  ]);
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (allow.has(name)) { continue; }
    const lines = fs.readFileSync(f, 'utf8').split('\n');
    for (let i = 0; i < lines.length; i++) {
      if (lines[i].indexOf("className = 'banner") === -1) { continue; }
      // 向上找最近的函数定义，取「函数头 → 手写行」整段判断是否委托。
      let j = i;
      while (j > 0 && j > i - 40 && !/function\s+\w+\s*\(/.test(lines[j])) { j--; }
      const body = lines.slice(j, i + 1).join('\n');
      if (body.indexOf('v2banner.show') === -1 && body.indexOf('bannerOf') === -1) {
        const m = lines[j].match(/function\s+(\w+)/);
        const fn = m ? m[1] : '?';
        // volume-drawer 的错误块在匿名 addEventListener/render 块里 ⇒ 用元素 id 认。
        if (exempt.has(name + ':' + fn)) { continue; }
        if (name === 'volume-drawer.js' && /v2-vd-(rule-errors|cache-state)/.test(body)) { continue; }
        // 静态「只读说明」块：文案在创建时就固定，没有状态变化，无需 live region。
        if (name === 'volume-drawer.js' && /未装配设置持久化后端|read_only/.test(body)) { continue; }
        bad.push(`${name}:${i + 1} fn=${fn}`);
      }
    }
  }
  assert.deepStrictEqual(bad, [],
    '状态横幅渲染必须委托 v2/banner.js（手写实现拿不到 aria-live/重试，2026-12-05 实测 3 处漏网）：'
    + '\n  ' + bad.join('\n  '));
});
test('别名兜底不得**伪造结果**（不得硬编码 retryable: true）', () => {
  // 背景（2026-12-03 审计）：三个视图各写了一份 `retryable: true` 的兜底实现。
  // 一旦加载顺序出错，它们会把「配额不足 / 接口不存在」也说成可重试 ——
  // 正好复活刚修掉的缺陷（给了假出路）。兜底必须**响亮失败**（throw）或返回明确空值，
  // 绝不能自己编一份"看起来正常"的结果。
  const bad = [];
  for (const f of sources()) {
    const name = path.basename(f);
    if (name === 'error-text.js') { continue; }
    const lines = fs.readFileSync(f, 'utf8').split('\n');
    lines.forEach((line, i) => {
      if (!ALIAS_RE.test(line)) { return; }
      // 别名赋值可能跨行（兜底函数体写在后续几行）⇒ 看接下来的 4 行。
      const window4 = lines.slice(i, i + 5).join('\n');
      if (/retryable\s*:\s*true/.test(window4)) {
        bad.push(`${name}:${i + 1} ${line.trim().slice(0, 70)}`);
      }
    });
  }
  assert.deepStrictEqual(bad, [],
    '别名兜底不得伪造 `retryable: true`（会复活「给了假出路」缺陷）；'
    + '缺依赖时应 throw 或显式返回空值：\n  ' + bad.join('\n  '));
});
