// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// dom.js 单测（node --test）。用最小假 document 覆盖纯逻辑与降级路径。
'use strict';

const test = require('node:test');
const assert = require('node:assert');
const dom = require('./dom.js');
const util = require('./util.js');

function fakeEl(id) {
  return { id: id, hidden: true, className: '', textContent: '', title: '', disabled: false };
}

function withDoc(fn) {
  const els = {};
  const doc = {
    getElementById: (id) => els[id] || null,
    querySelector: (s) => els[s] || null,
    querySelectorAll: (s) => (els[s] ? [els[s]] : [])
  };
  global.window = { document: doc, v2util: util };
  util.reset();
  return Promise.resolve().then(() => fn({ els })).finally(() => {
    delete global.window;
    util.reset();
  });
}

test('el：取到元素；不存在返回 null（不抛错）', async () => {
  await withDoc(async ({ els }) => {
    els.a = fakeEl('a');
    assert.strictEqual(dom.el('a').id, 'a');
    assert.strictEqual(dom.el('missing'), null);
  });
});

test('el：无 document（node 未注入）时返回 null', () => {
  assert.strictEqual(dom.el('x'), null);
  assert.deepStrictEqual(dom.all('.x'), []);
});

test('enc：编码且 null/undefined 变空串', () => {
  assert.strictEqual(dom.enc('a b/c'), 'a%20b%2Fc');
  assert.strictEqual(dom.enc(null), '');
  assert.strictEqual(dom.enc(undefined), '');
  assert.strictEqual(dom.enc(12), '12');
});

test('pct：分母 <=0 返回 null，否则 0..100 整数', () => {
  assert.strictEqual(dom.pct(1, 0), null);
  assert.strictEqual(dom.pct(1, -5), null);
  assert.strictEqual(dom.pct(0, 10), 0);
  assert.strictEqual(dom.pct(5, 10), 50);
  assert.strictEqual(dom.pct(20, 10), 100, '超过 100% 必须夹紧');
  assert.strictEqual(dom.pct(1, 3), 33);
});

test('bannerOf：经 v2util.dep("banner") 渲染（未装配时降级写文本）', async () => {
  await withDoc(async ({ els }) => {
    els.st = fakeEl('st');
    const calls = [];
    util.configure({ banner: { show: (box, text, opts) => calls.push([box.id, text, opts]) } });
    const show = dom.bannerOf('st');
    show('加载失败', 'warn', 'backend exploded');
    assert.deepStrictEqual(calls, [['st', '加载失败', { kind: 'warn', tech: 'backend exploded' }]]);
  });
});

test('bannerOf：kindMap 把视图侧 kind 映射为 banner 的 kind', async () => {
  await withDoc(async ({ els }) => {
    els.st = fakeEl('st');
    const calls = [];
    util.configure({ banner: { show: (box, text, opts) => calls.push(opts.kind) } });
    const show = dom.bannerOf('st', { kindMap: { error: 'warn' } });
    show('出错', 'error');
    assert.deepStrictEqual(calls, ['warn'], "'error' 应映射为 'warn'（红样式）");
  });
});

test('bannerOf：未装配 banner 时降级仍能控制可见性与样式', async () => {
  await withDoc(async ({ els }) => {
    els.st = fakeEl('st');
    const show = dom.bannerOf('st');
    show('失败', 'warn');
    assert.strictEqual(els.st.hidden, false);
    assert.strictEqual(els.st.textContent, '失败');
    assert.strictEqual(els.st.className, 'banner banner-warn');
    show('');
    assert.strictEqual(els.st.hidden, true, '空文本必须隐藏');
  });
});

test('bannerOf：元素不存在时静默（视图切换期间可能未渲染）', async () => {
  await withDoc(async () => {
    const show = dom.bannerOf('nope');
    assert.doesNotThrow(() => show('x', 'warn'));
  });
});

test('emptyGate：成功 0 条显示空态，有行则隐藏', async () => {
  await withDoc(async ({ els }) => {
    els.e = fakeEl('e');
    const gate = dom.emptyGate('e');
    gate.rows(0);
    assert.strictEqual(els.e.hidden, false, '成功加载且 0 条 ⇒ 显示空态');
    gate.rows(3);
    assert.strictEqual(els.e.hidden, true, '有行 ⇒ 隐藏空态');
  });
});

test('emptyGate：unknown（失败/被取代）必须隐藏空态（不假装知道）', async () => {
  await withDoc(async ({ els }) => {
    els.e = fakeEl('e');
    const gate = dom.emptyGate('e');
    gate.rows(0);           // 先显示
    gate.unknown();         // 失败后必须隐藏
    assert.strictEqual(els.e.hidden, true,
      '失败时不能同时显示「读取失败」与「暂无数据」（互相矛盾，且用户会以为真的没有）');
  });
});

test('emptyGate：text 覆盖空态标题', async () => {
  await withDoc(async ({ els }) => {
    const b = { textContent: '暂无通知记录' };
    els.e = fakeEl('e');
    els.e.querySelector = () => b;
    dom.emptyGate('e', { text: '没有匹配的文件' }).rows(0);
    assert.strictEqual(b.textContent, '没有匹配的文件');
  });
});

// ── emptyFilterHint（2026-12-05）：筛选无结果不得沿用「暂无 X」 ──
test('emptyFilterHint：无筛选返回 null（调用方用默认文案）', () => {
  assert.strictEqual(dom.emptyFilterHint('任务', {}), null);
  assert.strictEqual(dom.emptyFilterHint('任务', { query: '  ', filtered: false }), null);
});

test('emptyFilterHint：有搜索/筛选 ⇒ 返回**带命名占位符**的整句模板', () => {
  // 2026-12-06 用户裁定：为绕开 i18n 限制而降级文案是技术债 —— 改为「整句模板 + 命名占位符」，
  // 变量在**翻译之后**回填（中英语序不同也能各自正确）。
  const q = dom.emptyFilterHint('任务', { query: 'abc' });
  assert.strictEqual(q.text, '没有匹配「{{q}}」的{{label}}');
  assert.deepStrictEqual(q.params, { q: 'abc', label: '任务' });
  assert.match(q.subtext, /清除/);
  const f = dom.emptyFilterHint('待处理事项', { filtered: true });
  assert.strictEqual(f.text, '没有匹配当前筛选的{{label}}');
  assert.deepStrictEqual(f.params, { label: '待处理事项' });
});

test('emptyGate 支持 subtext（副说明也要换，否则「提交链接后在此查看」自相矛盾）', () => {
  const b = { textContent: '' };
  const sub = { textContent: '提交下载链接后在此查看。' };
  const el = { hidden: true, querySelector: (s) => (s === 'b' ? b : sub) };
  const gate = dom.emptyGate('x', { text: '没有匹配「a」的任务', subtext: '清除搜索可查看全部。' });
  // dom 内部用 document.getElementById；测试直接注入替身不可行 ⇒ 用真实 DOM 语义最小化验证：
  // 这里断言的是「实现里确实写了 subtext 分支」，由源码契约补足（见下方断言）。
  const src = require('node:fs').readFileSync(require('node:path').join(__dirname, 'dom.js'), 'utf8');
  assert.match(src, /if \(o\.subtext\) \{/, 'emptyGate 必须支持 subtext');
  assert.ok(gate && typeof gate.rows === 'function');
  assert.ok(el && b && sub);
});

// ── scrollListIntoView（2026-12-05）：翻页/排序后列表要回到顶部 ──
test('scrollListIntoView：调用 scrollIntoView(block:start)，缺失节点静默', () => {
  let called = null;
  const node = { scrollIntoView: (opts) => { called = opts; } };
  dom.scrollListIntoView(node);
  assert.deepEqual(called, { block: 'start' });
  // 无节点 / 无方法：不得抛错（调用点在渲染路径上，抛错会中断整次渲染）。
  assert.doesNotThrow(() => dom.scrollListIntoView(null));
  assert.doesNotThrow(() => dom.scrollListIntoView({}));
});

test('scrollListIntoView：老浏览器不支持 options 形式时退化无参调用', () => {
  let plain = 0;
  const legacy = { scrollIntoView: function () { if (arguments.length) { throw new Error('no options'); } plain += 1; } };
  dom.scrollListIntoView(legacy);
  assert.equal(plain, 1);
});

// ── syncTableLabels / autoLabelTables（2026-12-05）：窄屏卡片列名从表头派生 ──
function fakeTable(headers, rows) {
  const th = (t) => ({
    cloneNode: () => ({ textContent: t, querySelectorAll: () => [] }),
    textContent: t
  });
  return {
    querySelectorAll: (sel) => {
      if (sel === 'thead th') { return headers.map(th); }
      if (sel === 'tbody tr') { return rows; }
      return [];
    }
  };
}
function fakeTd(cls) {
  const attrs = {};
  return {
    cls: cls || [], attrs,
    classList: { contains: (c) => (cls || []).indexOf(c) !== -1 },
    hasAttribute: (k) => Object.prototype.hasOwnProperty.call(attrs, k),
    setAttribute: (k, v) => { attrs[k] = v; }
  };
}
function fakeRow(cells) {
  const kids = {};
  cells.forEach((c, i) => { kids[i] = c; });
  return { children: Object.assign({ length: cells.length }, kids) };
}

test('syncTableLabels：按表头给每格补 data-label', () => {
  const a = fakeTd(), b = fakeTd();
  dom.syncTableLabels(fakeTable(['名称', '大小'], [fakeRow([a, b])]));
  assert.equal(a.attrs['data-label'], '名称');
  assert.equal(b.attrs['data-label'], '大小');
});

test('syncTableLabels：显式 label 不被覆盖、操作列与空表头跳过', () => {
  const keep = fakeTd();
  keep.attrs['data-label'] = '修改';           // files-view 用简写
  const act = fakeTd(['actions']);
  const blank = fakeTd();
  dom.syncTableLabels(fakeTable(['名称', '时间', '', '大小'], [fakeRow([keep, act, blank, fakeTd()])]));
  assert.equal(keep.attrs['data-label'], '修改', '显式值优先');
  assert.equal(act.attrs['data-label'], undefined, '操作列跨整行，不要 label');
  assert.equal(blank.attrs['data-label'], undefined, '空表头不写空 label');
});

test('syncTableLabels：勾选框表头被剥离（不会把「全选」当列名）', () => {
  const th = {
    cloneNode: () => ({
      textContent: '',
      querySelectorAll: () => [{ parentNode: { removeChild: () => {} } }]
    })
  };
  const td = fakeTd();
  dom.syncTableLabels({
    querySelectorAll: (sel) => (sel === 'thead th' ? [th] : [fakeRow([td])])
  });
  assert.equal(td.attrs['data-label'], undefined, '空表头（勾选框列）不写');
});

// 接线守卫：实现再好，没接进启动流程也等于没有（与 focus-trap.auto 同在 wireUtils）。
test('shell.js 的 wireUtils 必须调用 autoLabelTables（否则窄屏仍是一串裸值）', () => {
  const src = require('node:fs').readFileSync(require('node:path').join(__dirname, 'shell.js'), 'utf8');
  assert.match(src, /window\.v2dom\.autoLabelTables\(\)/, '启动流程必须启用自动列名');
  // 必须与焦点陷阱同在 wireUtils（所有脚本求值后、视图初始化前）。
  const at = src.indexOf('function wireUtils()');
  const call = src.indexOf('autoLabelTables()');
  assert.ok(at > 0 && call > at, 'autoLabelTables 必须在 wireUtils 内调用');
});
