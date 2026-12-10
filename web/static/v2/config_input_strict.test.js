// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// config_input_strict.test.js：配置页数字输入必须「空=沿用」/「填错=报错」，不能静默丢弃或归零。
//
// 缺陷（2026-12-07，人工使用体验）：
//  - `parseBytes` 把「空」和「非法文本」都返回 null ⇒ 用户填 `1G` 后点保存，该字段被**静默丢弃**
//    （提示「没有需要保存的变更」或与其它改动一起保存时这一项悄悄没生效）；
//  - `rate_limit_requests: Number(raw) || 0` ⇒ 填 `abc` 得到 **0 = 关闭限流**（安全能力被静默关掉）。

const assert = require('node:assert/strict');
const path = require('node:path');
const test = require('node:test');

const m = require(path.join(__dirname, 'config-console.js'));

test('parseBytesStrict：空 ⇒ 沿用（null），非法 ⇒ 报错', () => {
  assert.deepEqual(m.parseBytesStrict(''), { ok: true, value: null, error: '' });
  assert.deepEqual(m.parseBytesStrict('  '), { ok: true, value: null, error: '' });
  assert.equal(m.parseBytesStrict('1073741824').value, 1073741824);
  for (const bad of ['1G', '1 GiB', '12.5', '-1', 'abc', '1e9']) {
    const r = m.parseBytesStrict(bad);
    assert.equal(r.ok, false, `${bad} 必须报错（不能静默丢弃）`);
    assert.ok(r.error.length > 0);
  }
});

test('parseCountStrict：0 合法（关闭），非法 ⇒ 报错而不是归零', () => {
  assert.deepEqual(m.parseCountStrict('0', '限流请求数'), { ok: true, value: 0, error: '' });
  assert.deepEqual(m.parseCountStrict('100', '限流请求数'), { ok: true, value: 100, error: '' });
  for (const bad of ['abc', '-1', '1.5', '1e3', '']) {
    const r = m.parseCountStrict(bad, '限流请求数');
    assert.equal(r.ok, false, `${JSON.stringify(bad)} 必须报错`);
    assert.ok(r.error.includes('限流请求数'));
  }
});

test('save 必须走 collect() 的 ok 判据（不得静默继续）', () => {
  const src = require('node:fs').readFileSync(path.join(__dirname, 'config-console.js'), 'utf8');
  // 失败时必须「清旧标记 → 横幅说明 → 标红字段 → 中止保存」，不得静默继续。
  const i = src.indexOf('var collected = collect();');
  const seg = src.slice(i, i + 500);
  assert.ok(i > 0, 'save 里必须调用 collect()');
  assert.match(seg, /if \(!collected\.ok\) \{/, '必须判断 ok');
  assert.match(seg, /banner\(collected\.error, 'warn'\)/, '必须把原因显示出来');
  assert.match(seg, /return;/, '必须中止保存');
});
