/* SPDX-License-Identifier: Apache-2.0 */
/* global module */
/*
 * user-volumes.test.js —— user-volumes.js 用户卷面板纯渲染模块单测。
 *
 * 运行：node --test web/static/user-volumes.test.js（已并入 make web-test）。
 * 覆盖：表格渲染 / 创建表单 / extra JSON 解析。
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');

const r = require(path.join(__dirname, 'user-volumes.js'));

// ---- userVolumesTableHtml ----
test('userVolumesTableHtml 空列表渲染空提示', () => {
  const html = r.userVolumesTableHtml([]);
  assert.ok(html.includes('暂无用户卷'));
  assert.ok(html.includes('创建'));
});

test('userVolumesTableHtml 渲染卷行（name/type/capacity/usage/删除按钮）', () => {
  const html = r.userVolumesTableHtml([
    { name: 'disk1', type: 'baidupcs', capacity: 107374182400, usage: 1073741824, extra: { bduss: 'x' } },
  ]);
  assert.ok(html.includes('disk1'));
  assert.ok(html.includes('baidupcs'));
  assert.ok(html.includes('100.00 GB'));
  assert.ok(html.includes('1.00 GB'));
  assert.ok(html.includes('data-name="disk1"'));
  assert.ok(html.includes('删除'));
});

test('userVolumesTableHtml 无限容量显示不限', () => {
  const html = r.userVolumesTableHtml([{ name: 'd2', type: 'baidupcs', capacity: 0 }]);
  assert.ok(html.includes('不限'));
});

test('userVolumesTableHtml 缓存列展示 extra.cache 摘要（复用 cache-pools 纯函数）', () => {
  const html = r.userVolumesTableHtml([
    { name: 'cloud', type: 'webdav', capacity: 0, extra: { cache: { enabled: true, pool: 'default' } } },
    { name: 'off', type: 'webdav', capacity: 0, extra: { cache: { enabled: false, pool: 'p1' } } },
    { name: 'plain', type: 'webdav', capacity: 0 },
  ]);
  assert.ok(html.includes('缓存</th>'), '用户卷表应有「缓存」列头');
  assert.ok(html.includes('已开启（default）'));
  assert.ok(html.includes('已关闭（p1）'));
});

test('userVolumesTableHtml 卷名 HTML 转义（防注入）', () => {
  const html = r.userVolumesTableHtml([{ name: '<script>x</script>', type: 'baidupcs', capacity: 0 }]);
  assert.ok(!html.includes('<script>'));
  assert.ok(html.includes('&lt;script&gt;'));
});

// ---- createUserVolumeFormHtml ----
test('createUserVolumeFormHtml 含 name/type/extra/capacity 字段', () => {
  const html = r.createUserVolumeFormHtml(['baidupcs']);
  assert.ok(html.includes('name'));
  assert.ok(html.includes('type'));
  assert.ok(html.includes('extra'));
  assert.ok(html.includes('capacity'));
  assert.ok(html.includes('baidupcs'));
});

test('createUserVolumeFormHtml type 下拉含已注册 backend 选项', () => {
  const html = r.createUserVolumeFormHtml(['baidupcs', 's3']);
  assert.ok(html.includes('<option value="baidupcs">baidupcs</option>'));
  assert.ok(html.includes('<option value="s3">s3</option>'));
});

// ---- parseExtra ----
test('parseExtra 解析合法 JSON 对象', () => {
  assert.deepStrictEqual(
    r.parseExtra('{"bduss":"abc","baidu_root":"/disk1"}'),
    { bduss: 'abc', baidu_root: '/disk1' }
  );
});

test('parseExtra 空串/空白返回空对象', () => {
  assert.deepStrictEqual(r.parseExtra(''), {});
  assert.deepStrictEqual(r.parseExtra('  '), {});
});

test('parseExtra 非法 JSON 返回错误', () => {
  const got = r.parseExtra('{bad json');
  assert.ok(typeof got === 'object' && got !== null && got.error, '应返回 {error:...}');
});

test('parseExtra 非对象（数组/标量）返回错误', () => {
  assert.ok(r.parseExtra('[1,2]').error, '数组应报错');
  assert.ok(r.parseExtra('"str"').error, '字符串应报错');
  assert.ok(r.parseExtra('42').error, '数字应报错');
});

// backendOptionsHtml 渲染 <option> 列表（V4 动态下拉：/api/backends 类型填充）。
test('backendOptionsHtml 渲染类型选项', () => {
  const html = r.backendOptionsHtml(['baidupcs', 'webdav']);
  assert.ok(html.includes('<option value="baidupcs">baidupcs</option>'));
  assert.ok(html.includes('<option value="webdav">webdav</option>'));
});

// Task 5 破坏性变更回归：/api/backends 返回 {type, category, fields} 对象数组，
// backendOptionsHtml 必须取 x.type，否则下拉渲染成 "[object Object]"（既有 user_volumes
// e2e 用例 TestUserVolumesE2E_BadType 等待「下拉恰为 [baidupcs]」超时即此根因）。
test('backendOptionsHtml 适配 /api/backends 对象数组（取 x.type，非 [object Object]）', () => {
  const html = r.backendOptionsHtml([
    { type: 'baidupcs', category: 'linked', fields: [] },
    { type: 's3', category: 'linked', fields: [] },
  ]);
  assert.ok(html.includes('<option value="baidupcs">baidupcs</option>'));
  assert.ok(html.includes('<option value="s3">s3</option>'));
  assert.ok(!html.includes('object Object'), '对象数组不应渲染为 "[object Object]"');
});

test('backendOptionsHtml 对象与字符串混合形态兼容', () => {
  const html = r.backendOptionsHtml(['webdav', { type: 'baidupcs', category: 'linked', fields: [] }]);
  assert.ok(html.includes('<option value="webdav">webdav</option>'));
  assert.ok(html.includes('<option value="baidupcs">baidupcs</option>'));
});

test('backendOptionsHtml 空列表返回空串', () => {
  assert.strictEqual(r.backendOptionsHtml([]), '');
  assert.strictEqual(r.backendOptionsHtml(null), '');
});

test('backendOptionsHtml 转义类型名（防注入）', () => {
  const html = r.backendOptionsHtml(['"><script>alert(1)</script>']);
  assert.ok(!html.includes('<script>'));
  assert.ok(html.includes('&quot;'));
});

test('unavailableBadgeHtml：装配失败的卷可见 + 给出可操作建议', () => {
  // 生产实测（2026-12-05）：vault 因「同一源路径被多个封装卷声明」装配失败，列表看不出异常。
  const html = r.unavailableBadgeHtml({
    name: 'vault', state: 'disabled',
    reason: '封装卷装配失败：enclosure: 同一源路径被多个封装卷声明: baidu 与 vault 同时声明 "mydisk:s"',
  });
  assert.match(html, /不可用/);
  assert.match(html, /修改本卷的 target，或删除本卷/, '必须把原因翻译成「怎么做」');
  assert.match(html, /title="[^"]*同一源路径被多个封装卷声明/, '原文必须可悬停查看');
  // active 卷不显示任何标记（不制造噪音）。
  assert.equal(r.unavailableBadgeHtml({ name: 'ok', state: 'active' }), '');
  assert.equal(r.unavailableBadgeHtml(null), '');
});

test('resolveTip：四类原因各有建议，未知原因不编造', () => {
  assert.match(r.resolveTip('后端构造失败：xxx'), /检查该卷的 extra 配置/);
  assert.match(r.resolveTip('注册失败：卷名重复'), /改卷名或先移除同名卷/);
  assert.match(r.resolveTip('type=enclosure 不可持久化'), /改写为 wrapper 类型/);
  assert.equal(r.resolveTip('某种未知错误'), '');
  assert.equal(r.resolveTip(''), '');
});
