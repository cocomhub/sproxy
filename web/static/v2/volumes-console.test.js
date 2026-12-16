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
  // 第二卷**没有 state 字段** ⇒ unknown（旧断言期望 'healthy' —— 那正是「未知当健康」的缺陷）。
  assert.deepStrictEqual(out[1], { name: 'ext', type: 'local', mode: '', capacity: 0, usage: 0, usageKnown: true, state: 'unknown' });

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
  // state/reason 也透传；**缺 state ⇒ unknown**（`active` 是「可用」结论，不能凭空给；
  // 服务端恒下发该字段，缺字段只可能来自旧服务端/中间层）。
  assert.deepStrictEqual(out, [{ name: 'u1', type: 'baidupcs', capacity: 0, usage: 5, state: 'unknown', reason: '' }]);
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

test('stateLabel：枚举翻中文；未知取值原样返回；空值 —', () => {
  assert.strictEqual(m.stateLabel('healthy'), '健康');
  assert.strictEqual(m.stateLabel('degraded'), '降级');
  assert.strictEqual(m.stateLabel('unknown'), '未知');
  assert.strictEqual(m.stateLabel('active'), '可用');
  assert.strictEqual(m.stateLabel('disabled'), '不可用');
  assert.strictEqual(m.stateLabel(''), '—');
  assert.strictEqual(m.stateLabel(undefined), '—');
  assert.strictEqual(m.stateLabel('brandnew'), 'brandnew');
});

test('stateLabel：中文词条必须在词典里（v2 整串查表）', () => {
  const i18nSrc = require('node:fs').readFileSync(require('node:path').join(__dirname, 'i18n.js'), 'utf8');
  for (const zh of ['健康', '降级', '未知', '可用', '不可用']) {
    assert.ok(i18nSrc.includes('"' + zh + '"'), '词条缺失: ' + zh);
  }
});

test('fieldsForType：按类型取 schema 字段（未知/脏数据 ⇒ 空）', () => {
  const backends = [
    { type: 'secretdata', fields: [{ key: 'target', required: true }, { key: 'secret_url', required: true }] },
    { type: 'baidupcs', fields: [{ key: 'bduss' }] },
  ];
  assert.deepStrictEqual(m.fieldsForType(backends, 'baidupcs'), [{ key: 'bduss' }]);
  assert.strictEqual(m.fieldsForType(backends, 'secretdata').length, 2);
  assert.deepStrictEqual(m.fieldsForType(backends, 'nope'), []);
  assert.deepStrictEqual(m.fieldsForType(null, 'x'), []);
  assert.deepStrictEqual(m.fieldsForType([null, 'x'], 'x'), []);
});

test('collectSchemaExtra：必填缺失上报、bool/number 类型化、空可选忽略', () => {
  const fields = [
    { key: 'target', required: true },
    { key: 'secret_url', required: true },
    { key: 'erasure', type: 'bool' },
    { key: 'workers', type: 'number' },
    { key: 'note' },
  ];
  const values = { target: 'default/enc', erasure: 'false', workers: '4', note: '  ' };
  const got = m.collectSchemaExtra(fields, (k) => values[k]);
  assert.deepStrictEqual(got.missing, ['secret_url']);
  assert.deepStrictEqual(got.extra, { target: 'default/enc', erasure: false, workers: 4 });

  // 全空 ⇒ 必填全报，可选不报。
  const empty = m.collectSchemaExtra(fields, () => '');
  assert.deepStrictEqual(empty.missing, ['target', 'secret_url']);
  assert.deepStrictEqual(empty.extra, {});

  // bool true / 非法 number 保留原文（交给服务端报错，不静默吞）。
  const got2 = m.collectSchemaExtra(fields.slice(2, 4), (k) => (k === 'erasure' ? 'true' : 'abc'));
  assert.deepStrictEqual(got2.extra, { erasure: true, workers: 'abc' });
});

test('fieldHint：关键字段有格式提示，未知字段不编造', () => {
  assert.ok(m.fieldHint('target').includes('卷名'));
  assert.ok(m.fieldHint('secret_url').includes('secrets://'));
  assert.ok(m.fieldHint('bduss').includes('BDUSS'));
  assert.strictEqual(m.fieldHint('unknown_field'), '');
  assert.strictEqual(m.fieldHint(undefined), '');
});

test('labelFor：英文优先 label_en，缺省回落 label/key', () => {
  const f = { key: 'target', label: '底层卷', label_en: 'Underlying volume' };
  assert.strictEqual(m.labelFor(f, 'en'), 'Underlying volume');
  assert.strictEqual(m.labelFor(f, 'zh'), '底层卷');
  // 无 label_en ⇒ 回落 label；无 label ⇒ 回落 key；空对象 ⇒ ''
  assert.strictEqual(m.labelFor({ key: 'x', label: '自定义' }, 'en'), '自定义');
  assert.strictEqual(m.labelFor({ key: 'x' }, 'en'), 'x');
  assert.strictEqual(m.labelFor(null, 'en'), '');
});

test('isCacheBindableType：仅远程非封装卷可绑定缓存池', () => {
  for (const t of ['webdav', 'baidupcs', 's3', 'sftp', 'ftp', 'cluster']) {
    assert.strictEqual(m.isCacheBindableType(t), true, t);
  }
  for (const t of ['', 'local', 'secretdata', 'secrets', 'enclosure']) {
    assert.strictEqual(m.isCacheBindableType(t), false, t);
  }
});

test('withCachePoolExtra：写成嵌套 extra.cache.pool 并保留其它 extra', () => {
  const out = m.withCachePoolExtra({ url: 'https://example.com' }, 'fresh-pool');
  assert.deepStrictEqual(out, { url: 'https://example.com', cache: { pool: 'fresh-pool' } });
  const empty = m.withCachePoolExtra({ url: 'x' }, '');
  assert.deepStrictEqual(empty, { url: 'x' }, '空池名不得写入 cache 段');
  const keep = m.withCachePoolExtra({ cache: { persist_private: true } }, 'p2');
  assert.deepStrictEqual(keep.cache, { persist_private: true, pool: 'p2' });
  const src = { url: 'x' };
  m.withCachePoolExtra(src, 'p1');
  assert.strictEqual(src.cache, undefined, '不得修改调用方对象');
});

test('resolvePresetTarget：前缀形态随卷名补全，普通目标原样返回', () => {
  assert.strictEqual(m.resolvePresetTarget('default/', 'enc1'), 'default/enc1');
  assert.strictEqual(m.resolvePresetTarget('default/', '  enc1  '), 'default/enc1');
  assert.strictEqual(m.resolvePresetTarget('default/', ''), 'default/');
  assert.strictEqual(m.resolvePresetTarget('default/enc1', 'other'), 'default/enc1');
  assert.strictEqual(m.resolvePresetTarget('', 'x'), '');
});

test('targetPreviewText/secretRefVolumes：目标语义预览与默认密钥引用检查', () => {
  assert.deepStrictEqual(m.targetPreviewParts('default/enc1'), { base: 'default', sub: 'enc1' });
  assert.deepStrictEqual(m.targetPreviewParts('default/a/b'), { base: 'default', sub: 'a/b' });
  assert.strictEqual(m.targetPreviewParts('default/'), null);
  assert.strictEqual(m.targetPreviewParts('default'), null);
  assert.strictEqual(m.targetPreviewParts(''), null);
  const preview = m.targetPreviewText('default/enc1');
  assert.ok(preview.includes('default') && preview.includes('enc1'));
  assert.strictEqual(m.targetPreviewText('default/'), '');
  const vols = [
    { name: 'enc1', extra: { secret_url: 'secrets://default-secrets/mykey' } },
    { name: 'other', extra: { secret_url: 'secrets://mykeys/datakey' } },
    { name: 'plain' },
    { name: 'enc2', extra: { secret_url: ' secrets://default-secrets/mykey ' } },
  ];
  assert.deepStrictEqual(m.secretRefVolumes(vols, 'mykey'), ['enc1', 'enc2']);
  assert.deepStrictEqual(m.secretRefVolumes(vols, 'missing'), []);
  assert.deepStrictEqual(m.secretRefVolumes(null, 'mykey'), []);
});
