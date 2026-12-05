// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./volumes-console.js');

test('normalizeVolumes：字段归一 + 坏条目过滤', () => {
  const out = m.normalizeVolumes({ volumes: [
    { name: 'default', type: 'local', mode: 'allow', capacity: 100, usage: 30, usage_known: true, state: 'healthy' },
    { name: 'ext', usage: 'x' }, null
  ] });
  assert.strictEqual(out.length, 2);
  assert.deepStrictEqual(out[0], { name: 'default', type: 'local', mode: 'allow', capacity: 100, usage: 30, usageKnown: true, state: 'healthy' });
  // 旧服务端无 usage_known ⇒ 视为已知（不改变既有展示）；坏 usage 归一为 0。
  assert.deepStrictEqual(out[1], { name: 'ext', type: 'local', mode: '', capacity: 0, usage: 0, usageKnown: true, state: 'healthy' });

  // usage_known=false ⇒ usageKnown 必须为 false（UI 据此显示「未知」而不是 0）。
  const unknown = m.normalizeVolumes({ volumes: [{ name: 'v', usage: 0, usage_known: false }] });
  assert.strictEqual(unknown[0].usageKnown, false);
});

test('normalizeVolumes：坏载荷返回空数组', () => {
  assert.deepStrictEqual(m.normalizeVolumes(null), []);
  assert.deepStrictEqual(m.normalizeVolumes({ volumes: 'x' }), []);
});

test('normalizeUserVolumes：剔除无名条目', () => {
  const out = m.normalizeUserVolumes({ volumes: [{ name: 'u1', type: 'baidupcs', capacity: 0, usage: 5 }, {}] });
  // state/reason 也透传（缺字段 ⇒ active 且 reason 为空）。
  assert.deepStrictEqual(out, [{ name: 'u1', type: 'baidupcs', capacity: 0, usage: 5, state: 'active', reason: '' }]);
  assert.deepStrictEqual(m.normalizeUserVolumes(null), []);
});

test('normalizeSecrets：仅保留非空字符串', () => {
  assert.deepStrictEqual(m.normalizeSecrets({ secrets: ['a', '', 3, null, 'b'] }), ['a', 'b']);
  assert.deepStrictEqual(m.normalizeSecrets(null), []);
});

test('parseKV：忽略空行/注释、按首个 = 切分、去空白', () => {
  const out = m.parseKV(['# comment', 'url=https://example.com/a', '', '  user = demo  ', 'novalue', ''].join(String.fromCharCode(10)));
  assert.deepStrictEqual(out, { url: 'https://example.com/a', user: 'demo' });
  assert.deepStrictEqual(m.parseKV(''), {});
});
