// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// inflight.js 单测（node --test）。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const inflight = require('./inflight.js');

function fakeBtn() {
  return {
    disabled: false,
    textContent: '删除',
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = v; },
    removeAttribute(k) { delete this.attrs[k]; }
  };
}

test('guard：执行期间禁用并忽略重复触发', async () => {
  const btn = fakeBtn();
  let calls = 0;
  let release;
  const guarded = inflight.guard(btn, () => {
    calls += 1;
    return new Promise((r) => { release = r; });
  });
  const p = guarded();
  assert.strictEqual(calls, 1);
  assert.strictEqual(btn.disabled, true, '执行期间必须禁用');
  assert.strictEqual(btn.attrs['aria-busy'], 'true');

  // 连点 3 次：全部被忽略（不重复提交）。
  guarded(); guarded(); guarded();
  assert.strictEqual(calls, 1, '重复触发必须被忽略');

  release();
  await p;
  assert.strictEqual(btn.disabled, false, '结束后恢复可用');
  assert.strictEqual(btn.attrs['aria-busy'], undefined);
});

test('guard：失败后恢复可用且不吞异常', async () => {
  const btn = fakeBtn();
  const guarded = inflight.guard(btn, () => Promise.reject(new Error('boom')));
  await assert.rejects(guarded(), /boom/, '失败必须原样抛出（由调用方提示）');
  assert.strictEqual(btn.disabled, false);
});

test('guard：同步动作不进入 busy（没有 Promise 就没有在途态）', () => {
  const btn = fakeBtn();
  let n = 0;
  const guarded = inflight.guard(btn, () => { n += 1; return n; });
  assert.strictEqual(guarded(), 1);
  assert.strictEqual(guarded(), 2, '同步动作可重复调用（不是写请求）');
  assert.strictEqual(btn.disabled, false);
});

test('label：执行期间替换文案，结束后还原', async () => {
  const btn = fakeBtn();
  let release;
  const guarded = inflight.guard(btn, () => new Promise((r) => { release = r; }), { label: '处理中…' });
  const p = guarded();
  assert.strictEqual(btn.textContent, '处理中…');
  release();
  await p;
  assert.strictEqual(btn.textContent, '删除', '结束后必须还原原文案');
});

test('btn 为 null：不保护但仍执行（视图未渲染时不应崩）', async () => {
  let n = 0;
  const guarded = inflight.guard(null, () => { n += 1; return Promise.resolve(); });
  await guarded();
  await guarded();
  assert.strictEqual(n, 2);
});

test('enter：幂等恢复（重复调用 restore 不报错、不改状态）', () => {
  const btn = fakeBtn();
  const restore = inflight.enter(btn, 'x');
  restore();
  restore();
  assert.strictEqual(btn.disabled, false);
  assert.strictEqual(btn.textContent, '删除');
});

test('enter：原本 disabled 的按钮恢复后仍 disabled（不越权解锁）', () => {
  const btn = fakeBtn();
  btn.disabled = true;
  const restore = inflight.enter(btn);
  restore();
  assert.strictEqual(btn.disabled, true, '不能把调用前就禁用的按钮变成可用');
});
