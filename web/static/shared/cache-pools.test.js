// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache-pools.test.js —— 「远程卷本地缓存」Web UI 纯函数单测（node --test）。
//
// 覆盖（设计 §5.3）：
//   - 用量/命中率格式化（formatCacheUsage：字节 + 百分比，单一实现）；
//   - 池视图归一化（服务端 snake_case → 前端 camelCase，含每盘明细）；
//   - 单卷统计文案（条目/字节/awaiting_upload 原因分解）与基线/来源文案；
//   - 清空确认文案（普通清空 / awaiting_upload 强制丢弃两种）；
//   - 旧版卷列表的 extra.cache 摘要列。
//
// 实现用 ESM `import`（与本任务简报一致）；cache-pools.js 自身是 classic script + CJS：
// 浏览器以 `<script>` 加载（挂全局 `cachePools`），Node 侧经 CJS 命名导出被 import 静态识别。

import fsMod from 'node:fs';
import pathMod from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import assert from 'node:assert/strict';

const dirMod = pathMod.dirname(fileURLToPath(import.meta.url));
// 纯函数层已抽到 cache-pools-format.js（normalizePools/normalizePoolConfig 等正文在那里）；
// DOM 装配（render/applyCanManage/…）仍在 cache-pools.js。
const fmtSrc = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools-format.js'), 'utf8');

import {
  formatCacheBytes,
  formatCacheUsage,
  formatCacheHitRate,
  normalizePools,
  poolUsagePct,
  formatStorageText,
  parseRemoteCacheCounters,
  formatRemoteCacheHitLine,
  formatCacheVolumeStats,
  localOnlyReasonText,
  cacheSourceLabel,
  cacheBaselineText,
  cacheExtraText,
  cachePurgeConfirmMessage,
  cachePurgeForceConfirmMessage,
  formatEntryState,
  buildEntriesQuery,
  buildContentQuery,
  clampEntryRange,
  stepEntryOffset,
  formatHexDump,
  poolUsageSnippet,
  poolDeletable,
  buildPoolCreatePayload,
  formatPoolOps,
  normalizePoolConfig,
  formatPoolPersisted,
  formatPoolConfigLine,
  formatPoolVolumes,
  formatUnresolvedReasons,
} from './cache-pools.js';

test('formatCacheUsage renders bytes and hit rate', () => {
  assert.equal(formatCacheUsage({ used: 1024, max: 4096, hits: 4, misses: 4 }), '1.0 KiB / 4.0 KiB（使用 25%） · 命中率 50.0%');
});

test('formatCacheUsage：无上限/无命中样本时不伪造', () => {
  assert.equal(formatCacheUsage({ used: 1024, max: 0 }), '1.0 KiB / 不限');
  assert.equal(formatCacheUsage({ used: 0, max: 0 }), '0 B / 不限');
  assert.equal(formatCacheUsage({}), '0 B / 不限');
  assert.equal(formatCacheUsage(null), '0 B / 不限');
  // 命中样本存在但总量为 0 时也不显示百分比（避免 0/0 的 NaN%）。
  assert.equal(formatCacheUsage({ used: 8, max: 16, hits: 0, misses: 0 }), '8 B / 16 B（使用 50%）');
});

test('formatCacheBytes：二进制单位、1 位小数、非法值归零', () => {
  assert.equal(formatCacheBytes(512), '512 B');
  assert.equal(formatCacheBytes(1024), '1.0 KiB');
  assert.equal(formatCacheBytes(1536), '1.5 KiB');
  assert.equal(formatCacheBytes(1024 * 1024), '1.0 MiB');
  assert.equal(formatCacheBytes(null), '0 B');
  assert.equal(formatCacheBytes(-1), '0 B');
  assert.equal(formatCacheBytes('abc'), '0 B');
});

test('formatCacheHitRate：hits/(hits+misses)，无样本 → —', () => {
  assert.equal(formatCacheHitRate(4, 4), '50.0%');
  assert.equal(formatCacheHitRate(3, 1), '75.0%');
  assert.equal(formatCacheHitRate(0, 0), '—');
  assert.equal(formatCacheHitRate(null, null), '—');
});

test('normalizePools：snake_case 视图归一 + 丢弃空项', () => {
  const pools = normalizePools({
    pools: [{
      name: 'default', used: 5, capacity: 100, entries: 2, awaiting_upload: 1,
      storages: [{ index: 0, root: '/cache/a', used: 5, max_bytes: 100, available: 95, available_known: true, unavailable: false }],
    }, null],
  });
  assert.equal(pools.length, 1);
  assert.deepEqual(pools[0], {
    name: 'default', used: 5, capacity: 100, entries: 2, localOnly: 1,
    hits: 0, misses: 0, ui_owned: false, ops: null,
    // volumes：使用该池的卷（缺省空数组，删除前必须能看到「谁在用」）
    volumes: [],
    // config：声明配置回显（缺省时全空，不编造）——新增字段，非「丢字段」
    config: {
      defaultAction: '', watermark: 0, reserveMin: 0, maxEntryBytes: 0, maxBytes: 0,
      ttlVerifySec: 0, verifyBudget: 0, policyRules: 0, policyMatch: [], persisted: '',
    },
    storages: [{ index: 0, root: '/cache/a', used: 5, maxBytes: 100, available: 95, availableKnown: true, unavailable: false }],
  });
  assert.deepEqual(normalizePools(null), []);
  assert.deepEqual(normalizePools({}), []);
});

test('poolUsagePct：容量 0/缺省 → null（不限），否则取整并截顶 100', () => {
  assert.equal(poolUsagePct({ used: 1, capacity: 4 }), 25);
  assert.equal(poolUsagePct({ used: 5, capacity: 4 }), 100);
  assert.equal(poolUsagePct({ used: 1, capacity: 0 }), null);
  assert.equal(poolUsagePct(null), null);
});

test('formatStorageText：盘序号/用量/绝对路径/不可用标注', () => {
  assert.equal(
    formatStorageText({ index: 0, used: 3072, maxBytes: 4096, root: '/cache/a', unavailable: false }),
    '#0 · 3.0 KiB / 4.0 KiB · /cache/a',
  );
  assert.equal(formatStorageText({ index: 2, used: 1, maxBytes: 0, unavailable: true }), '#2 · 1 B / 不限（不可用）');
});

test('parseRemoteCacheCounters：只认 sproxy_remote_cache_{hits,misses}_total', () => {
  const text = [
    '# HELP sproxy_remote_cache_hits_total x',
    'sproxy_remote_cache_hits_total 7',
    'sproxy_remote_cache_misses_total 3',
    'sproxy_remote_cache_evicted_entries_total 99', // 非目标指标不得误取
    'sproxy_volume_cache_hits_total 5',             // 另一子系统（卷状态内存缓存）不得混入
  ].join('\n');
  assert.deepEqual(parseRemoteCacheCounters(text), { hits: 7, misses: 3 });
  assert.deepEqual(parseRemoteCacheCounters(''), { hits: 0, misses: 0 });
  assert.deepEqual(parseRemoteCacheCounters(null), { hits: 0, misses: 0 });
});

test('formatRemoteCacheHitLine：无样本 → 明确文案，不显示 0%', () => {
  assert.equal(formatRemoteCacheHitLine({ hits: 7, misses: 3 }), '全局命中率 70.0%（hits 7 / misses 3）');
  assert.match(formatRemoteCacheHitLine(null), /^命中率 —/);
});

test('formatCacheVolumeStats：条目/字节 + awaiting_upload 原因分解', () => {
  assert.equal(
    formatCacheVolumeStats({
      entries: 3, bytes: 3072,
      states: {
        clean: { entries: 2, bytes: 2048 },
        awaiting_upload: { entries: 1, bytes: 1024 },
        unverified: { entries: 0, bytes: 0 },
      },
      awaiting_upload: { count: 1, bytes: 1024, reasons: { remote_existed: 1 } },
    }),
    // 按状态分桶（服务端 states 一直有，此前只展示总数）：clean/awaiting_upload/unverified 各自
    // 条目 + 字节（0 条的桶不显示）；待补传原因单独一段。
    '条目 3 · 3.0 KiB · 已一致 2（2.0 KiB） / 待补传 1（1.0 KiB） · 待补传原因 remote_existed 1',
  );
  // 无 states（旧服务端/精简响应）⇒ 退化为只显示总数，不报错。
  assert.equal(formatCacheVolumeStats({ entries: 3, bytes: 3072 }), '条目 3 · 3.0 KiB');
  // 无待补传时不追加尾段。
  assert.equal(formatCacheVolumeStats({ entries: 3, bytes: 3072, awaiting_upload: { count: 0 } }), '条目 3 · 3.0 KiB');
  // 未启用/不可读 → 明确文案，不伪装成 0。
  assert.equal(formatCacheVolumeStats(null), '统计不可用（该卷未启用缓存或池不可用）');
});

test('localOnlyReasonText：按 key 排序、空原因 → 空串', () => {
  assert.equal(localOnlyReasonText({ pending_upload: 2, remote_existed: 1 }), 'pending_upload 2、remote_existed 1');
  assert.equal(localOnlyReasonText({}), '');
  assert.equal(localOnlyReasonText(null), '');
});

test('cacheSourceLabel：运行期覆盖 / 配置文件基线 / 未知', () => {
  assert.equal(cacheSourceLabel('runtime'), '运行期覆盖');
  assert.equal(cacheSourceLabel('baseline'), '配置文件基线');
  assert.equal(cacheSourceLabel(''), '—');
  assert.equal(cacheSourceLabel('other'), '—');
});

test('cacheBaselineText：声明式基线摘要（enabled/pool/persist_private/purge_on_disable）', () => {
  assert.equal(cacheBaselineText({ enabled: true, pool: 'default' }), '开启 · 池 default');
  assert.equal(cacheBaselineText({ enabled: false, pool: 'p1' }), '关闭 · 池 p1');
  assert.equal(
    cacheBaselineText({ enabled: true, pool: 'p1', persist_private: true, purge_on_disable: true }),
    '开启 · 池 p1 · 私密卷落盘 · 声明关闭时清空（当前未接线）',
  );
  // 缺池/非法输入：显式占位，不抛错。
  assert.equal(cacheBaselineText({ enabled: true }), '开启 · 池 —');
  assert.equal(cacheBaselineText(null), '—');
  assert.equal(cacheBaselineText('x'), '—');
});

test('cacheExtraText：extra.cache → 开关/池摘要（旧版卷列表列）', () => {
  assert.equal(cacheExtraText({ cache: { enabled: true, pool: 'default' } }), '已开启（default）');
  assert.equal(cacheExtraText({ cache: { enabled: false, pool: 'p1' } }), '已关闭（p1）');
  // enabled 缺省 = 默认开启（与后端 baselineEnabled 一致）。
  assert.equal(cacheExtraText({ cache: { pool: 'p1' } }), '已开启（p1）');
  assert.equal(cacheExtraText({ cache: { enabled: true } }), '已开启');
  assert.equal(cacheExtraText({}), '-');
  assert.equal(cacheExtraText(null), '-');
});

test('cachePurgeConfirmMessage：含卷名/条数/字节 + awaiting_upload 警示', () => {
  const msg = cachePurgeConfirmMessage('ext', {
    entries: 3, bytes: 3072, awaiting_upload: { count: 1, bytes: 1024 },
  });
  assert.match(msg, /清空卷 "ext" 的本地缓存/);
  assert.match(msg, /3 条/);
  assert.match(msg, /3\.0 KiB/);
  assert.match(msg, /1 条尚未补传远端/);
  assert.match(msg, /强制丢弃/);
  // 纯 clean 统计：不出现 awaiting_upload 警示。
  const clean = cachePurgeConfirmMessage('ext', { entries: 2, bytes: 2048, awaiting_upload: { count: 0 } });
  assert.doesNotMatch(clean, /awaiting_upload|强制/);
});

test('cachePurgeForceConfirmMessage：明确丢弃条数与不可恢复', () => {
  const msg = cachePurgeForceConfirmMessage('ext', 2);
  assert.match(msg, /2 条/);
  assert.match(msg, /强制丢弃/);
  assert.match(msg, /不可恢复/);
  // 待补传数为 0/非法时按 1 条下限描述，避免「丢弃 0 条」的误导文案。
  assert.match(cachePurgeForceConfirmMessage('ext', 0), /1 条/);
});


test('formatEntryState：三种状态有中文说明，未知原样返回', () => {
  assert.match(formatEntryState('clean'), /已与远端一致/);
  assert.match(formatEntryState('awaiting_upload'), /待补传/);
  assert.match(formatEntryState('unverified'), /待核对/);
  assert.equal(formatEntryState('weird'), 'weird');
  assert.equal(formatEntryState(''), '—');
});

test('buildEntriesQuery：空过滤省略、必带 offset/limit、值做 URL 编码', () => {
  assert.equal(buildEntriesQuery({}, 0, 50), 'offset=0&limit=50');
  assert.equal(
    buildEntriesQuery({ volume: 'ext', state: 'clean', prefix: 'alice/user' }, 100, 50),
    'volume=ext&state=clean&prefix=alice%2Fuser&offset=100&limit=50');
});

test('buildContentQuery：range 夹取 + volume/path 编码', () => {
  assert.equal(
    buildContentQuery('ext', 'alice/user/a b.bin', -5, 999999),
    'volume=ext&path=alice%2Fuser%2Fa%20b.bin&offset=0&length=65536');
});

test('clampEntryRange：默认 4 KiB、上限 64 KiB、offset 不越过 size', () => {
  assert.deepEqual(clampEntryRange(0, 0, 0), { offset: 0, length: 4096 });
  assert.deepEqual(clampEntryRange(-3, 100000, 0), { offset: 0, length: 65536 });
  assert.deepEqual(clampEntryRange(999, 16, 10), { offset: 10, length: 16 });
});

test('stepEntryOffset：首段不倒退、末段不越过 size', () => {
  assert.equal(stepEntryOffset(0, 4096, 10000, -1), 0);
  assert.equal(stepEntryOffset(4096, 4096, 10000, 1), 8192);
  // 下一段会越过 size ⇒ 停在原地（不产生空页）。
  assert.equal(stepEntryOffset(8192, 4096, 10000, 1), 8192);
});

test('formatHexDump：16 字节一行、绝对偏移前缀、ASCII 右侧', () => {
  const hex = '000102030405060708090a0b0c0d0e0f' + '616263';
  const ascii = '................abc';
  const lines = formatHexDump(hex, ascii, 16);
  assert.equal(lines.length, 2);
  assert.match(lines[0], /^00000010 {2}0001 0203 0405 0607 0809 0a0b 0c0d 0e0f/);
  assert.match(lines[0], /\|\.{16}\|$/);
  assert.match(lines[1], /^00000020 {2}6162 63/);
  assert.match(lines[1], /\|abc\|$/);
  assert.deepEqual(formatHexDump('', '', 0), []);
});

test('poolDeletable：只有 ui_owned 的池可删', () => {
  assert.equal(poolDeletable({ name: 'a', ui_owned: true }), true);
  assert.equal(poolDeletable({ name: 'a' }), false);
  assert.equal(poolDeletable(null), false);
});

test('buildPoolCreatePayload：校验池名/路径/容量并构造请求体', () => {
  const bad = buildPoolCreatePayload({ name: '', path: '/x' });
  assert.equal(bad.ok, false);
  assert.match(bad.error, /池名/);
  assert.equal(buildPoolCreatePayload({ name: 'a b', path: '/x' }).ok, false);
  assert.equal(buildPoolCreatePayload({ name: 'ok', path: '' }).ok, false);
  assert.equal(buildPoolCreatePayload({ name: 'ok', path: '/x', maxMiB: -1 }).ok, false);

  const good = buildPoolCreatePayload({ name: 'pool-1', path: '/var/cache', maxMiB: 512, defaultAction: 'nocache', match: '^s/' });
  assert.equal(good.ok, true);
  assert.equal(good.payload.name, 'pool-1');
  assert.equal(good.payload.storages[0].max_bytes, 512 * 1024 * 1024);
  assert.equal(good.payload.default_action, 'nocache');
  assert.deepEqual(good.payload.policy, [{ match: '^s/', action: 'cache' }]);
  // 无 match ⇒ 不产生 policy（继承 default_action）。
  assert.equal(buildPoolCreatePayload({ name: 'p', path: '/x', maxMiB: 0 }).payload.policy, undefined);
});

test('formatCacheUsage：传入 hits/misses 时展示命中率（池卡片接线回归）', () => {
  // 回归背景（2026-12-01 实测）：API 从 #1403 起已有 hits/misses，但池卡片渲染只传
  // used/max ⇒ 命中率永远不显示（字段白暴露）。此处锁死「传了就要显示」。
  assert.equal(formatCacheUsage({ used: 0, max: 512, hits: 3, misses: 1 }), '0 B / 512 B（使用 0%） · 命中率 75.0%');
  // 无样本 ⇒ 不追加百分比（不伪造 0%）。
  assert.equal(formatCacheUsage({ used: 0, max: 512, hits: 0, misses: 0 }), '0 B / 512 B（使用 0%）');
});

test('pgMissingRanges / pgSpanText 被 UI 接线（源码断言 + 行为断言）', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  // 回归背景：UI 网格此前只画格子，没有「还缺哪几段」；CLI 有而 UI 没有会造成口径不一致。
  assert.match(src, /pgMissingRanges/, 'UI 必须调用共享的 pgMissingRanges（与 CLI 同语义）');
  assert.match(src, /pgMergeSpans/, '已缓存/未缓存必须共用 pgMergeSpans');
  assert.match(src, /v2-cp-grid-missing-only/, '必须接「只看缺失」开关');
  assert.match(src, /v2-cp-grid-missing-min/, '必须接「最小缺失段」下拉');
  // checkbox 判据必须是 .checked（.value 恒为 "on" 的坑）。
  assert.match(src, /onlyBox\.checked/, '勾选判据必须是 .checked');
});

test('formatPoolOps：状态库/淘汰/核对的耗时与次数（无样本 → 空串，不伪造 0ms）', () => {
  // 全是 0/缺省 ⇒ 空串（UI 不渲染一行没意义的 "0ms"）。
  assert.equal(formatPoolOps(null), '');
  assert.equal(formatPoolOps({}), '');
  // 有样本 ⇒ 分三段：落盘 / 淘汰 / 核对，耗时按 ms 或 µs 渲染（nanos → 可读）。
  const txt = formatPoolOps({
    flushes: 12, access_flushes: 34, snapshot_calls: 5,
    flush_nanos_max: 4100200, snapshot_nanos_max: 1800300,
    evict_rounds: 3, evict_entries: 17, evict_nanos_max: 2044000,
    verify_rounds: 2, verify_nanos_max: 900000,
  });
  assert.ok(txt.indexOf('落盘') >= 0, txt);
  assert.ok(txt.indexOf('淘汰') >= 0, txt);
  assert.ok(txt.indexOf('核对') >= 0, txt);
  assert.ok(txt.indexOf('4.1ms') >= 0, txt);   // 4100200ns
  assert.ok(txt.indexOf('2.0ms') >= 0, txt);   // 2044000ns
  assert.ok(txt.indexOf('900µs') >= 0, txt);   // 900000ns
});

test('normalizePools：ops 原样透传（否则池卡片永远拿不到性能观测）', () => {
  const out = normalizePools({ pools: [{ name: 'p', ops: { flushes: 3, evict_rounds: 1 } }] });
  assert.deepEqual(out[0].ops, { flushes: 3, evict_rounds: 1 });
  // 缺省/非法 ⇒ null（不伪造 {}，避免 formatPoolOps 误判"有样本"）。
  assert.equal(normalizePools({ pools: [{ name: 'q' }] })[0].ops, null);
  assert.equal(normalizePools({ pools: [{ name: 'r', ops: 'x' }] })[0].ops, null);
});

test('buildPoolCreatePayload：缓存目录必须绝对（Windows 盘符/UNC 也算）', () => {
  // 回归背景：此前只校验「非空」，相对路径要等服务端 400 才知道错，且错误常一闪而过。
  for (const bad of ['rel/path', './x', '..', 'cache']) {
    const r = buildPoolCreatePayload({ name: 'p', path: bad });
    assert.equal(r.ok, false, bad + ' 应被拒');
    assert.match(r.error, /绝对路径/);
  }
  for (const ok of ['/var/cache/sproxy', 'D:\\cache', 'C:/cache', '\\\\srv\\share']) {
    assert.equal(buildPoolCreatePayload({ name: 'p', path: ok }).ok, true, ok + ' 应通过');
  }
});

test('normalizePoolConfig / formatPoolPersisted：显式区分「UI 创建」与「配置文件声明」', () => {
  // 用户实测反馈「接口创建的重启后好像没了」——持久化来源必须显式可见。
  const ui = normalizePoolConfig({ default_action: 'nocache', policy_rules: 1, policy_match: ['^s/'], persisted: 'ui' });
  assert.equal(ui.defaultAction, 'nocache');
  assert.deepEqual(ui.policyMatch, ['^s/']);
  assert.match(formatPoolPersisted(ui), /UI 创建/);
  assert.match(formatPoolPersisted(ui), /重启自动恢复/);

  const yaml = normalizePoolConfig({ default_action: 'cache', persisted: 'yaml' });
  assert.match(formatPoolPersisted(yaml), /配置文件/);
  assert.doesNotMatch(formatPoolPersisted(yaml), /重启自动恢复/);

  // 未知/缺字段 ⇒ 不编造（unknown 单独一态；完全缺失 ⇒ 空串不渲染）。
  assert.equal(formatPoolPersisted(normalizePoolConfig({ persisted: 'unknown' })), '来源未知');
  assert.equal(formatPoolPersisted(normalizePoolConfig({})), '');
});

test('formatPoolConfigLine：技术名摘要，只列有值的项（缺项不占位）', () => {
  const line = formatPoolConfigLine(normalizePoolConfig({
    default_action: 'nocache', policy_rules: 1, policy_match: ['^s/'],
    watermark: 0.75, max_entry_bytes: 134217728,
  }));
  assert.equal(line, 'nocache · 1 rule ^s/ · wm 0.75 · entry≤128.0 MiB');
  // 全空 ⇒ 空串（不出现「默认 · 0 条规则」这类噪音）。
  assert.equal(formatPoolConfigLine(normalizePoolConfig({})), '');
  // 多规则复数 + 无 match 时不拼接空段。
  assert.equal(formatPoolConfigLine(normalizePoolConfig({ policy_rules: 2 })), '2 rules');
});

test('池行渲染接配置回显（源码断言）', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  assert.match(src, /formatPoolPersisted\(p\.config\)/, '池行必须渲染持久化来源');
  assert.match(src, /formatPoolConfigLine\(p\.config\)/, '池行必须渲染配置摘要');
  assert.match(fmtSrc, /config: normalizePoolConfig\(p\.config\)/, 'normalizePools 必须透传 config（字段白暴露老坑）');
});

test('formatPoolVolumes：显式说明「谁在用 / 能不能删」', () => {
  // 删池会因「仍被卷引用」409，但删除之前必须能看到「谁在用」——否则只能靠 409 文案反推。
  assert.equal(formatPoolVolumes([]), '未被任何卷引用（可安全删除）');
  assert.equal(formatPoolVolumes(null), '未被任何卷引用（可安全删除）');
  assert.equal(formatPoolVolumes(['ext']), '被 1 个卷使用：ext');
  assert.equal(formatPoolVolumes(['a', 'b']), '被 2 个卷使用：a, b');
});

test('池行渲染接「使用卷」（源码断言 + normalizePools 透传）', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  assert.match(src, /formatPoolVolumes\(p\.volumes\)/, '池行必须渲染使用卷');
  assert.match(fmtSrc, /volumes: Array\.isArray\(p\.volumes\)/, 'normalizePools 必须透传 volumes（字段白暴露老坑）');
  const pools = normalizePools({pools: [{name: 'p', volumes: ['ext', 'v2']}]});
  assert.deepEqual(pools[0].volumes, ['ext', 'v2']);
  // 缺字段 ⇒ 空数组（不是 undefined，避免渲染层再判空一次）。
  assert.deepEqual(normalizePools({pools: [{name: 'p'}]})[0].volumes, []);
});

test('applyCanManage：非 admin 隐藏新建入口并给只读说明（源码契约）', () => {
  // jsdom 缺失，这里用最小假 DOM 断言行为（与其它用 el() 的用例同风格）。
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  // 服务端能力位必须被消费（此前按钮对所有登录用户可见 ⇒ 填完表单才 403）。
  assert.match(src, /applyCanManage\(body && body\.can_manage === true\)/, 'load() 必须消费 can_manage');
  assert.match(src, /btn\.hidden = !can/, '非 admin 必须隐藏「新建缓存池」');
  assert.match(src, /v2-cp-ro-note/, '非 admin 必须显示只读说明');
  // 切回可管理时要恢复按钮（不能单向隐藏）。
  assert.match(src, /note\.textContent = can \? '' :/, '可管理时必须清空只读说明');
});

test('renderDisabledPools：装配失败的池必须可见（否则只看到「没有缓存池」）', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  // 服务端 disabled[] 必须被消费，且渲染到独立容器（不能混进池表）。
  assert.match(src, /renderDisabledPools\(body && body\.disabled\)/, 'load() 必须消费 disabled[]');
  assert.match(src, /v2-cp-disabled/, '必须有独立容器显示被禁用的池');
  assert.match(src, /（已禁用，未生效）/, '文案必须明确「未生效」');
  // 空列表 ⇒ 隐藏（不占位）。
  assert.match(src, /if \(items\.length === 0\) \{ box\.hidden = true; return; \}/, '无禁用池时必须隐藏容器');
});

test('formatUnresolvedReasons：原因分布按名排序（与服务端/CLI 同口径）', () => {
  assert.equal(formatUnresolvedReasons({ not_found: 40, meta_missing: 3 }), 'meta_missing=3 not_found=40');
  assert.equal(formatUnresolvedReasons({ not_found: 1 }), 'not_found=1');
  // 空/缺失 ⇒ 空串（不占位、不编造）。
  assert.equal(formatUnresolvedReasons({}), '');
  assert.equal(formatUnresolvedReasons(null), '');
  assert.equal(formatUnresolvedReasons(undefined), '');
});

test('未解析列渲染原因（源码契约）', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  // 老坑：服务端加了字段、UI 不接 ⇒ 用户永远只看到数字。
  assert.match(src, /formatUnresolvedReasons\(f\.unresolved_reasons\)/, '未解析列必须消费 unresolved_reasons');
  assert.match(src, /u\.title = reasons/, '原因必须可直接悬停查看');
});

test('缓存文件行必须键盘可达（只绑 click 会把键盘用户挡在外面）', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  // 行可点击 → 必须有 tabindex + role + Enter/Space 处理。
  assert.match(src, /tr\.tabIndex = 0/, '可点击行必须可聚焦');
  assert.match(src, /setAttribute\('role', 'button'\)/, '必须声明 role=button');
  assert.match(src, /keydown/, '必须处理键盘事件');
  assert.match(src, /ev\.key === 'Enter' \|\| ev\.key === ' '/, '必须支持 Enter 与空格');
  assert.match(src, /ev\.preventDefault\(\)/, '空格必须 preventDefault（否则页面滚动）');
});

// ── 键盘可达（2026-12-05）：非按钮的可点击单元格也必须能聚焦并用 Enter/空格触发 ──
test('makeActivatable：tabIndex/role/keydown 三要素齐全，空格被 preventDefault', () => {
  const src = fsMod.readFileSync(pathMod.join(pathMod.dirname(fileURLToPath(import.meta.url)), 'cache-pools.js'), 'utf8');
  assert.match(src, /function makeActivatable\(node, activate\)/, '必须有统一的可激活化 helper');
  assert.match(src, /node\.tabIndex = 0;/, '可聚焦');
  assert.match(src, /node\.setAttribute\('role', 'button'\)/, '读屏宣告语义');
  assert.match(src, /ev\.key === 'Enter' \|\| ev\.key === ' '/, 'Enter 与空格都要触发');
  assert.match(src, /ev\.preventDefault\(\)/, '空格必须阻止页面滚动');
  // 两处「点击复制完整路径」的单元格必须走 helper（纯 click 会让键盘用户无法复制）。
  assert.match(src, /makeActivatable\(path, copyPath\)/, '条目路径单元格');
  assert.match(src, /makeActivatable\(pathCell, onPathActivate\)/, '文件路径单元格');
});

test('render：条目/文件/删池入口仅在 can_manage=true 时渲染（非 admin 不展示必 403 的按钮）', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  // 非 admin：入口不渲染（此前按钮存在但 handler 恒 403，用户点了才知道）。
  assert.match(src, /if \(canManage\) \{/, '操作列必须按 can_manage 分流');
  assert.match(src, /需管理员/, '非 admin 必须给出原因而不是空白');
  assert.match(src, /canManage && poolDeletable\(p\)/, '删池按钮同样 admin-only');
  // canManage 必须由服务端能力位赋值（不能恒 true）。
  assert.match(src, /canManage = can === true;/, 'canManage 必须来自 can_manage');
});

test('慢端点必须有加载态：/files 与 /file 聚合期间显示「加载中」', () => {
  const src = fsMod.readFileSync(pathMod.join(dirMod, 'cache-pools.js'), 'utf8');
  // 实测 2000+ 文件时 /files ~8s、/file ~6s：无反馈 = 用户以为打开了空白页。
  assert.match(src, /filesLoading\('加载中/, 'loadFiles 必须先渲染加载行');
  assert.match(src, /gridBanner\('加载中/, 'openFileGrid 必须先给出加载提示');
});

test('poolUsageSnippet：生成绑定到卷的配置片段（含池名/extra.cache.pool/密文前缀说明）', () => {
  const s = poolUsageSnippet('mydisk-cipher');
  assert.ok(s.includes('volumes:'), '应给出 volumes 片段');
  assert.ok(s.includes('pool: mydisk-cipher'), '应填入池名');
  assert.ok(s.includes('cipher_prefixes'), '应说明密文目标卷需 cipher_prefixes');
  // 空池名用占位符，不产成 `pool: undefined`
  const empty = poolUsageSnippet('');
  assert.ok(empty.includes('pool: <池名>'));
  assert.ok(!empty.includes('undefined'));
});
