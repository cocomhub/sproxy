// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

'use strict';
const test = require('node:test');
const assert = require('node:assert');
const m = require('./trash.js');

test('normalizeEntries：字段归一 + 过滤坏条目', () => {
  const out = m.normalizeEntries({ entries: [
    { trash_rel: 'user/a.txt.__deleted__', name: 'a.txt', volume: 'default' },
    { trash_rel: 'user/b.txt.__deleted__' },
    null
  ] });
  assert.strictEqual(out.length, 2);
  assert.deepStrictEqual(out[0], { rel: 'user/a.txt.__deleted__', name: 'a.txt', volume: 'default' });
  assert.strictEqual(out[1].name, 'user/b.txt.__deleted__');
});

test('trashDisplayName：剥掉内部 user/ 桶前缀（与文件列表口径一致）', () => {
  // 真机 2026-12-15：服务端 name=user/local-del.txt，文件页显示 local-del.txt。
  assert.strictEqual(m.trashDisplayName('user/local-del.txt'), 'local-del.txt');
  assert.strictEqual(m.trashDisplayName('user/dir/a.txt'), 'dir/a.txt');
  assert.strictEqual(m.trashDisplayName('user/user/nested.txt'), 'user/nested.txt');
  assert.strictEqual(m.trashDisplayName('plain.txt'), 'plain.txt');
  assert.strictEqual(m.trashDisplayName(''), '');
  assert.strictEqual(m.trashDisplayName(null), '');
  const out = m.normalizeEntries({ entries: [
    { trash_rel: 'trash/x.__deleted__1', name: 'user/dir/a.txt', volume: 'default' }
  ] });
  assert.strictEqual(out[0].name, 'dir/a.txt');
  assert.strictEqual(out[0].rel, 'trash/x.__deleted__1', 'rel 必须保持原样供恢复/删除使用');
});

test('normalizeEntries：坏载荷返回空数组', () => {
  assert.deepStrictEqual(m.normalizeEntries(null), []);
  assert.deepStrictEqual(m.normalizeEntries({ entries: 'x' }), []);
});

test('volumeOptions：首次出现序去重、忽略空卷', () => {
  const opts = m.volumeOptions([
    { volume: 'main' }, { volume: '' }, { volume: 'v2' }, { volume: 'main' }, null
  ]);
  assert.deepStrictEqual(opts, ['main', 'v2']);
  assert.deepStrictEqual(m.volumeOptions(null), []);
});

test('filterByVolume：空 = 全部，非空按卷过滤', () => {
  const list = [{ volume: 'main' }, { volume: 'v2' }, { volume: '' }];
  assert.strictEqual(m.filterByVolume(list, '').length, 3);
  assert.deepStrictEqual(m.filterByVolume(list, 'v2'), [{ volume: 'v2' }]);
  assert.deepStrictEqual(m.filterByVolume(list, 'nope'), []);
  assert.deepStrictEqual(m.filterByVolume(null, 'v2'), []);
});

test('formatRetention：Go duration → 人类可读；坏值返回空（不编造天数）', () => {
  assert.strictEqual(m.formatRetention('168h0m0s'), '7 天');
  assert.strictEqual(m.formatRetention('24h0m0s'), '1 天');
  assert.strictEqual(m.formatRetention('36h0m0s'), '36 小时');
  assert.strictEqual(m.formatRetention('90m0s'), '90 分钟');
  assert.strictEqual(m.formatRetention('45s'), '45 秒');
  // 坏/空/零/负数 ⇒ 空串（调用方保留通用文案）。
  assert.strictEqual(m.formatRetention(''), '');
  assert.strictEqual(m.formatRetention(null), '');
  assert.strictEqual(m.formatRetention('0s'), '');
  assert.strictEqual(m.formatRetention('-1h0m0s'), '');
  assert.strictEqual(m.formatRetention('30 days'), '');
});

test('emptyToastText：0 条必须说「本来就是空的」，不得声称已清空', () => {
  // 服务端 removed=0（回收站本来就空）⇒ 不能说「已清空」（用户无从判断是空还是没生效）。
  assert.strictEqual(m.emptyToastText(0), '回收站本来就是空的');
  assert.strictEqual(m.emptyToastText(3), '已清空 3 个条目');
  // 旧服务端无 removed ⇒ 回落通用文案（不猜数量）。
  assert.strictEqual(m.emptyToastText(null), '回收站已清空');
  assert.strictEqual(m.emptyToastText(undefined), '回收站已清空');
});

// ---- 回收站列表的「结果是否完整」（2026-12-04 读面契约）----
//
// 缺陷：某卷遍历失败时后端静默跳过（`_ = WalkDir` + `continue`）⇒ 200 且无标记
// ⇒ 用户以为「回收站里只有这些」。现在后端给 `partial`/`failed_volumes`，UI 必须说出来。
test('trashPartialNotice: 仅 partial===true 时提示；其余空串', () => {
  assert.strictEqual(m.trashPartialNotice({ partial: true }),
    '部分卷的回收站读取失败，下列条目可能不完整（可稍后刷新重试）');
  assert.strictEqual(m.trashPartialNotice({ partial: false }), '');
  assert.strictEqual(m.trashPartialNotice({}), '');
  assert.strictEqual(m.trashPartialNotice(null), '');
  assert.strictEqual(m.trashPartialNotice({ partial: 'true' }), ''); // 弱类型不算
});

test('trashPartialNotice: 文案必须整句命中词典；load 必须真的显示它', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const notice = m.trashPartialNotice({ partial: true });
  const i18nSrc = fs.readFileSync(path.join(__dirname, 'i18n.js'), 'utf8');
  assert.ok(i18nSrc.includes('"' + notice + '"'), '词条缺失: ' + notice);
  const src = fs.readFileSync(path.join(__dirname, 'trash.js'), 'utf8');
  assert.match(src, /var notice = trashPartialNotice\(body\)/, 'load 必须调用 trashPartialNotice');
  assert.match(src, /if \(notice\) \{ banner\(/, 'load 必须把提示显示出来');
});
