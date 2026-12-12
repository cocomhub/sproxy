// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { nextIndex, trap, focusables } = require('./focus-trap.js');

test('nextIndex：循环前进/后退与边界回绕', () => {
  // 3 个元素：0→1→2→0（前进），0→2→1→0（后退）
  assert.strictEqual(nextIndex(-1, 3, false), 0, '焦点不在容器内 ⇒ 前进到首个');
  assert.strictEqual(nextIndex(-1, 3, true), 2, '焦点不在容器内 ⇒ 后退到末尾');
  assert.strictEqual(nextIndex(0, 3, false), 1);
  assert.strictEqual(nextIndex(2, 3, false), 0, '末尾前进回绕到首个');
  assert.strictEqual(nextIndex(0, 3, true), 2, '首个后退回绕到末尾');
  assert.strictEqual(nextIndex(1, 1, false), 0, '单元素恒为自身');
  assert.strictEqual(nextIndex(0, 0, false), -1, '空容器返回 -1');
});

// --- 最小 DOM 替身（纯 node 环境，不引入 jsdom） ---
function fakeEl(opts) {
  const listeners = {};
  const el = {
    hidden: !!opts.hidden,
    offsetParent: opts.hidden ? null : {},
    children: opts.children || [],
    getClientRects: () => (opts.hidden ? [] : [{}]),
    getAttribute: (k) => {
      if (opts.ariaHidden && k === 'aria-hidden') { return 'true'; }
      if (opts.tabindex !== undefined && k === 'tabindex') { return String(opts.tabindex); }
      return null;
    },
    querySelectorAll: () => el.children,
    addEventListener: (t, fn) => { (listeners[t] = listeners[t] || []).push(fn); },
    removeEventListener: (t, fn) => { listeners[t] = (listeners[t] || []).filter((f) => f !== fn); },
    dispatch: (t, ev) => (listeners[t] || []).forEach((f) => f(ev)),
    focus: () => { doc.activeElement = el; },
    isConnected: true,
    contains: (n) => n === el || (el.children || []).indexOf(n) >= 0,
  };
  return el;
}

let doc;
function makeDoc() {
  const listeners = {};
  doc = {
    activeElement: null,
    defaultView: null,
    body: { style: { overflow: '' } },
    addEventListener: (t, fn) => { (listeners[t] = listeners[t] || []).push(fn); },
    removeEventListener: (t, fn) => { listeners[t] = (listeners[t] || []).filter((f) => f !== fn); },
    dispatch: (t, ev) => (listeners[t] || []).forEach((f) => f(ev)),
  };
  return doc;
}

test('focusables：排除 hidden / aria-hidden / 不可见元素', () => {
  const visible = fakeEl({});
  const hidden = fakeEl({ hidden: true });
  const ariaHidden = fakeEl({ ariaHidden: true });
  const zeroRect = fakeEl({ hidden: true }); // offsetParent null + 无 rect
  const box = fakeEl({});
  box.children = [visible, hidden, ariaHidden, zeroRect];
  const got = focusables(box);
  assert.deepStrictEqual(got, [visible], '只保留真正可见可聚焦的元素');
  assert.deepStrictEqual(focusables(null), []);
});

test('trap：Tab 在容器内循环，Shift+Tab 反向，release 恢复原焦点', () => {
  makeDoc();
  const a = fakeEl({});
  const b = fakeEl({});
  const c = fakeEl({});
  const box = fakeEl({});
  box.children = [a, b, c];
  const opener = fakeEl({});
  doc.activeElement = opener;

  let prevented = 0;
  const ev = (shift) => ({ key: 'Tab', shiftKey: shift, preventDefault: () => { prevented += 1; } });

  const release = trap(box, doc);

  // **焦点在容器外** ⇒ 不干预（可能上层还有别的模态；抢焦点比不抢更糟）。
  doc.activeElement = opener;
  doc.dispatch('keydown', ev(false));
  assert.strictEqual(doc.activeElement, opener, '焦点在模态外时不应抢焦点');
  assert.strictEqual(prevented, 0);

  // 焦点进入容器后：a → b → c → 回绕 a（**文档级**监听，容器末尾也不会逃出去）
  doc.activeElement = a;
  doc.dispatch('keydown', ev(false));
  assert.strictEqual(doc.activeElement, b);
  doc.dispatch('keydown', ev(false));
  assert.strictEqual(doc.activeElement, c);
  doc.dispatch('keydown', ev(false));
  assert.strictEqual(doc.activeElement, a, 'Tab 到末尾应回绕到首个（不逃到背后页面）');

  // Shift+Tab：a → 回绕 c
  doc.dispatch('keydown', ev(true));
  assert.strictEqual(doc.activeElement, c, 'Shift+Tab 在首个应回绕到末尾');

  // 非 Tab 键不干预
  const before = prevented;
  doc.dispatch('keydown', { key: 'a', preventDefault: () => { prevented += 1; } });
  assert.strictEqual(prevented, before);

  // release：恢复打开前的焦点，并解绑（再按 Tab 不再被劫持）。
  release();
  assert.strictEqual(doc.activeElement, opener, 'release 应恢复到打开前的焦点');
  doc.activeElement = c;
  const cnt = prevented;
  doc.dispatch('keydown', ev(false));
  assert.strictEqual(prevented, cnt, 'release 后不应再劫持 Tab');
});

test('trap：容器内无可聚焦元素时把焦点留在容器（不逃到背后页面）', () => {
  makeDoc();
  const box = fakeEl({});
  box.children = [];
  let prevented = 0;
  trap(box, doc);
  doc.activeElement = box;   // 焦点在容器上（容器内无可聚焦元素）
  doc.dispatch('keydown', { key: 'Tab', shiftKey: false, preventDefault: () => { prevented += 1; } });
  assert.strictEqual(prevented, 1, '必须阻止默认行为');
});

// ── 背景滚动锁（2026-12-05）：模态打开时背景不得滚动，关闭后恢复 ──
//
// 缺陷背景：修前全仓没有一处设 body.style.overflow ⇒ 触控板在模态内滚动会滚走背后页面，
// 关闭后位置错乱。锁放在 trap/release（auto() 给所有 aria-modal 自动挂）⇒ 一处覆盖全部。
test('trap 锁背景滚动，release 恢复原值', () => {
  const d = makeDoc();
  d.body.style.overflow = 'auto';
  const box = fakeEl({});
  const release = trap(box, d);
  assert.strictEqual(d.body.style.overflow, 'hidden', '模态打开时必须锁住背景滚动');
  release();
  assert.strictEqual(d.body.style.overflow, 'auto', '关闭后恢复原值（不是清空）');
});

test('嵌套模态：关内层不解锁外层，全部关闭才恢复', () => {
  const d = makeDoc();
  d.body.style.overflow = 'scroll';
  const releaseOuter = trap(fakeEl({}), d);
  const releaseInner = trap(fakeEl({}), d);
  assert.strictEqual(d.body.style.overflow, 'hidden');
  releaseInner();
  assert.strictEqual(d.body.style.overflow, 'hidden', '外层仍开着 ⇒ 必须保持锁定');
  releaseOuter();
  assert.strictEqual(d.body.style.overflow, 'scroll', '全部关闭才恢复');
});

test('release 幂等：重复调用不会提前解锁/计数变负', () => {
  const d = makeDoc();
  d.body.style.overflow = '';
  const r1 = trap(fakeEl({}), d);
  const r2 = trap(fakeEl({}), d);
  r1(); r1();                       // 重复释放同一个
  assert.strictEqual(d.body.style.overflow, 'hidden', 'r2 仍持锁 ⇒ 不得解锁');
  r2();
  assert.strictEqual(d.body.style.overflow, '', '归零后恢复为空');
});

test('tabindex="-1" 的 button 不进陷阱的 Tab 序列（命令面板 option 行）', () => {
  // 缺陷（2026-12-12 实测）：命令面板 21 条命令都是 `<button tabindex="-1">`（焦点应留在
  // combobox 输入框，靠 ↑↓ + aria-activedescendant 高亮），但 `FOCUSABLE` 里的
  // `button:not([disabled])` 把它们全算了进来 ⇒ Tab 要从 21 个选项里走过去。
  const d = makeDoc();
  const opt = fakeEl({ tabindex: -1 });
  const input = fakeEl({});
  const box = fakeEl({ children: [opt, input] });
  const list = focusables(box, d);
  assert.strictEqual(list.length, 1, 'tabindex=-1 的选项必须被排除（只剩输入框）');
  assert.strictEqual(list[0], input);
});
