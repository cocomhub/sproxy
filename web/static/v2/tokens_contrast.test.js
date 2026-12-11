// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// tokens_contrast.test.js：设计 token 的**文字对比度**门禁（2026-12-11 实测缺口）。
//
// 缺陷：浅色主题里 `--accent` 当**小号文字**用不合格 —— 在 hover 行（`--surface-3` #eef0f4）上
// 只有 **4.19**，在 `--surface-2` 上 4.46（WCAG AA 要求 4.5）。浏览器实测时静态态看不出
// （accent 在 `--surface` 上 4.78），一 hover 就掉下来。
// 修法：引入 `--accent-text`（浅色 = `--accent-hover`，三种底色 5.27/5.61/6.02），
// 小号强调文字统一用它；图标/边框/背景仍用 `--accent`。
//
// 本门禁直接**解析 tokens.css 的十六进制**做对比度计算（不依赖浏览器），改色值即红。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const css = fs.readFileSync(path.join(__dirname, 'tokens.css'), 'utf8');

/** blockOf 取某个选择器块内的变量表（浅色 `:root` / 深色 `[data-theme="dark"]`）。 */
function blockOf(selector, from) {
  const i = css.indexOf(from || selector);
  assert.ok(i >= 0, `找不到 ${from || selector} 块`);
  const open = css.indexOf('{', i);
  const close = css.indexOf('}', open);
  const body = css.slice(open + 1, close);
  const vars = {};
  for (const line of body.split('\n')) {
    const m = /^\s*(--[a-z0-9-]+)\s*:\s*([^;]+);/i.exec(line);
    if (m) { vars[m[1]] = m[2].trim(); }
  }
  return vars;
}

const LIGHT = blockOf(':root', ':root');
const DARK = blockOf('[data-theme="dark"]', '[data-theme="dark"]');

function rgb(hex) {
  const h = String(hex).replace('#', '');
  assert.ok(/^[0-9a-f]{6}$/i.test(h), `不是 6 位十六进制：${hex}`);
  return [0, 2, 4].map((i) => parseInt(h.slice(i, i + 2), 16));
}

function lum(c) {
  const f = (v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); };
  return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]);
}

function ratio(a, b) {
  const la = lum(rgb(a));
  const lb = lum(rgb(b));
  const hi = Math.max(la, lb), lo = Math.min(la, lb);
  return (hi + 0.05) / (lo + 0.05);
}

const BGS = ['--surface', '--surface-2', '--surface-3', '--bg'];
const FGS = ['--text', '--text-2', '--text-3', '--accent-text'];

test('两个主题都定义了 --accent-text（小号强调文字专用）', () => {
  assert.ok(LIGHT['--accent-text'], '浅色主题缺 --accent-text');
  assert.ok(DARK['--accent-text'], '深色主题缺 --accent-text');
});

for (const [name, vars] of [['light', LIGHT], ['dark', DARK]]) {
  test(`${name}：正文/次要/三级/accent-text 在四种底色上均 ≥ 4.5`, () => {
    for (const fg of FGS) {
      assert.ok(vars[fg], `${name} 缺 ${fg}`);
      for (const bg of BGS) {
        const r = ratio(vars[fg], vars[bg]);
        assert.ok(r >= 4.5, `${name}：${fg} on ${bg} 对比度 ${r.toFixed(2)} < 4.5`);
      }
    }
  });
}

test('accent 作为**小号文字**不合格，必须用 accent-text（防止回退）', () => {
  // 浅色 --accent on --surface-3 实测 4.19：这条用例把「为什么需要 accent-text」钉住。
  const r = ratio(LIGHT['--accent'], LIGHT['--surface-3']);
  assert.ok(r < 4.5, `浅色 --accent on --surface-3 现在 ${r.toFixed(2)}；若已达标可重评 token 设计`);
  // 组件里的 10px 排序箭头必须用 accent-text。
  const comp = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
  const rule = comp.slice(comp.indexOf('.sort-mark {'), comp.indexOf('.sort-mark {') + 120);
  assert.match(rule, /color: var\(--accent-text\)/, 'sort-mark 必须用 --accent-text');
  // 「未知」进度格：强调色压在 accent 混色底上只有 3.54 ⇒ 正文色。
  const pg = comp.slice(comp.indexOf('.pg-unknown {'), comp.indexOf('.pg-unknown {') + 160);
  assert.match(pg, /color: var\(--text\)/, 'pg-unknown 必须用正文色');
});

/**
 * ringInner 解析 `--ring` 的**内圈颜色**（第一个色标）。
 * `--ring: 0 0 0 2px var(--accent-text), 0 0 0 5px rgba(...)` ⇒ 取 `var(--accent-text)` 解析成十六进制。
 */
function ringInner(vars) {
  const m = /0 0 0 \d+px\s+(var\(--[a-z0-9-]+\)|#[0-9a-fA-F]{3,6}|rgba?\([^)]+\))/.exec(vars['--ring'] || '');
  assert.ok(m, `--ring 里找不到内圈颜色：${vars['--ring']}`);
  const tok = m[1];
  const vm = /^var\((--[a-z0-9-]+)\)$/.exec(tok);
  if (vm) { return vars[vm[1]]; }
  return tok;
}

for (const [name, vars] of [['light', LIGHT], ['dark', DARK]]) {
  test(`${name}：焦点环内圈是实色且与四种底色 ≥ 3:1（WCAG 1.4.11）`, () => {
    const inner = ringInner(vars);
    assert.match(inner, /^#[0-9a-f]{6}$/i, `${name} 焦点环内圈必须是实色十六进制：${inner}`);
    for (const bg of BGS) {
      const r = ratio(inner, vars[bg]);
      assert.ok(r >= 3, `${name}：焦点环 ${inner} on ${bg} 只有 ${r.toFixed(2)} < 3`);
    }
  });
}

test('焦点环不得退回「只有半透明色」（此前 22% 强调色与白底仅 1.33）', () => {
  for (const [name, vars] of [['light', LIGHT], ['dark', DARK]]) {
    const ring = vars['--ring'] || '';
    // 首个色标必须不是 rgba(...)（半透明）；内圈半透明 = 对比度必然掉到 1.x–2.x。
    const first = /0 0 0 \d+px\s+([^,]+)/.exec(ring);
    assert.ok(first, `${name} --ring 结构不对：${ring}`);
    assert.ok(!/^rgba\(/.test(first[1].trim()), `${name} 焦点环内圈不得是半透明色：${first[1]}`);
  }
});

/** mixHex 把 fg 以 alpha 混到 bg 上（模拟 `color-mix(in srgb, fg N%, bg)`）。 */
function mixHex(fg, bg, alpha) {
  const a = rgb(fg), b = rgb(bg);
  const m = [0, 1, 2].map((i) => Math.round(a[i] * alpha + b[i] * (1 - alpha)));
  return '#' + m.map((v) => v.toString(16).padStart(2, '0')).join('');
}

const STATUS = ['ok', 'warn', 'bad', 'info'];

for (const [name, vars] of [['light', LIGHT], ['dark', DARK]]) {
  test(`${name}：状态色文字变体在「状态色混色底」上 ≥4.5（pill 12% / 进度格 16–18%）`, () => {
    for (const k of STATUS) {
      const fg = vars[`--${k}-text`];
      const orig = vars[`--${k}`];
      assert.ok(fg, `${name} 缺 --${k}-text`);
      // pill：12% 混色，可出现在 --surface / --surface-2 / --surface-3（hover 行）
      for (const bg of ['--surface', '--surface-2', '--surface-3']) {
        const mixed = mixHex(orig, vars[bg], 0.12);
        const r = ratio(fg, mixed);
        assert.ok(r >= 4.5, `${name}：--${k}-text on 12% mix(${bg}) 只有 ${r.toFixed(2)} < 4.5`);
      }
      // 进度格：16% / 18% 混色，底色固定 --surface-2
      for (const a of [0.16, 0.18]) {
        const mixed = mixHex(orig, vars['--surface-2'], a);
        const r = ratio(fg, mixed);
        assert.ok(r >= 4.5, `${name}：--${k}-text on ${a * 100}% mix(--surface-2) 只有 ${r.toFixed(2)} < 4.5`);
      }
    }
  });
}

test('pill/进度格必须用状态文字变体（防止退回原始状态色）', () => {
  const comp = fs.readFileSync(path.join(__dirname, 'components.css'), 'utf8');
  for (const k of STATUS) {
    const pill = comp.slice(comp.indexOf(`.pill-${k} {`), comp.indexOf(`.pill-${k} {`) + 160);
    const want = 'color: var(--' + k + '-text)';
    assert.ok(pill.indexOf(want) >= 0, `.pill-${k} 必须用 --${k}-text`);
  }
  for (const cls of ['pg-done', 'pg-partial', 'pg-active', 'pg-failed',
    'ct-stage-done', 'ct-stage-cur', 'ct-stage-fail', 'ct-badge-warn']) {
    const rule = comp.slice(comp.indexOf(`.${cls} {`), comp.indexOf(`.${cls} {`) + 200);
    assert.match(rule, /color: var\(--[a-z]+-text\)/, `.${cls} 必须用状态文字变体`);
  }
  // 任何「状态色直接当文字色」都视为回退（颜色/边框仍可用原始状态色）。
  for (const k of STATUS) {
    const bare = 'color: var(--' + k + ')';
    assert.ok(comp.indexOf(bare) < 0, `不得再出现「${bare}」——状态色当小字不合格，用 --${k}-text`);
  }
});
